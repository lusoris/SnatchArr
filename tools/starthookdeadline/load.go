// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// skippedDirs are never scanned: dependencies, the SPA, and fixtures.
var skippedDirs = map[string]bool{
	"node_modules": true,
	"testdata":     true,
	"vendor":       true,
	"web":          true,
}

// maxFiles bounds the files one scan reads (HISS-02).
const maxFiles = 20000

// maxTags bounds the custom build tags a module may use, each of which costs one load (HISS-02).
const maxTags = 16

// maxLoads bounds the loads that run at once in the process: each starts go commands that compile
// the build graph's export data and holds a type-checked module in memory (HISS-06).
const maxLoads = 4

// loadSlots hands out the maxLoads load slots.
var loadSlots = make(chan struct{}, maxLoads)

// acquireLoad waits for a load slot or the end of ctx; the returned func gives the slot back.
func acquireLoad(ctx context.Context) (func(), error) {
	select {
	case loadSlots <- struct{}{}:
		return func() { <-loadSlots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for a load slot: %w", ctx.Err())
	}
}

// target is one GOOS/GOARCH pair a load builds for, with the custom build tags set on it.
type target struct {
	goos, goarch string
	tags         []string
}

// repositoryTargets are the platforms the repository builds its binaries and images for: the
// linux/amd64 and linux/arm64 image platforms of .github/workflows/release-build.yml, whose
// Dockerfile cross-compiles with CGO_ENABLED=0. The first one also carries the custom-tag loads.
var repositoryTargets = []target{{goos: "linux", goarch: "amd64"}, {goos: "linux", goarch: "arm64"}}

// loadMode asks go/packages for syntax and types of the module's own packages; without NeedDeps
// the dependencies come from compiler export data, which carries their full types, so that calls
// into them resolve by object identity at a fraction of the memory of checking them from source.
const loadMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
	packages.NeedImports | packages.NeedTypes | packages.NeedSyntax |
	packages.NeedTypesInfo | packages.NeedTypesSizes | packages.NeedModule

// program is one load of the module for one target: its SSA form and the facts the analysis reads.
type program struct {
	fset  *token.FileSet
	root  string
	ssa   *ssa.Program
	pkgs  []*packages.Package // the module's own packages
	named []*types.Named      // named non-interface types the module declares
	lits  map[ast.Node]*ssa.Function
	idx   index
	impls map[implKey][]*ssa.Function
}

// implKey names an interface method for the implementer cache.
type implKey struct {
	iface *types.Interface
	name  string
}

// loadProgram loads the module under root for tgt and builds its SSA form. A package of the
// module or of its dependencies that does not load is an error: its types would be unreliable.
func loadProgram(ctx context.Context, root string, tgt target) (*program, []string, error) {
	release, err := acquireLoad(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	fset := token.NewFileSet()
	cfg := &packages.Config{
		Context:    ctx,
		Mode:       loadMode,
		Dir:        root,
		Fset:       fset,
		Env:        targetEnv(tgt),
		BuildFlags: buildFlags(tgt),
	}
	loaded, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, nil, fmt.Errorf("load packages for %s/%s: %w", tgt.goos, tgt.goarch, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("load packages: %w", err)
	}
	if err := packageErrors(loaded); err != nil {
		return nil, nil, err
	}
	roots := moduleRoots(root, loaded)
	if len(roots) == 0 {
		return nil, nil, fmt.Errorf("no Go packages under %s", root)
	}
	prog, ssaPkgs := ssautil.Packages(roots, ssa.BuilderMode(0))
	prog.Build()
	p := &program{fset: fset, root: root, ssa: prog, pkgs: roots, impls: map[implKey][]*ssa.Function{}}
	p.index(ssaPkgs)
	tags := ignoredTags(ctx, roots)
	return p, tags, nil
}

// targetEnv is the environment of one load: the caller's, for the target platform.
func targetEnv(tgt target) []string {
	return append(os.Environ(), "GOOS="+tgt.goos, "GOARCH="+tgt.goarch, "CGO_ENABLED=0", "GOFLAGS=-mod=readonly")
}

// buildFlags passes the target's custom build tags to the go command.
func buildFlags(tgt target) []string {
	if len(tgt.tags) == 0 {
		return nil
	}
	return []string{"-tags=" + strings.Join(tgt.tags, ",")}
}

// packageErrors reports the first load error of any package in the graph.
func packageErrors(roots []*packages.Package) error {
	var errs []error
	count := 0
	packages.Visit(roots, nil, func(pkg *packages.Package) {
		for _, e := range pkg.Errors {
			if count < 8 {
				errs = append(errs, fmt.Errorf("%s: %s", pkg.PkgPath, e.Msg))
			}
			count++
		}
	})
	if count == 0 {
		return nil
	}
	return fmt.Errorf("load packages: %d errors: %w", count, errors.Join(errs...))
}

// moduleRoots keeps the packages that live under root (the module being scanned), without the
// ones in directories the scan leaves out, and at most maxFiles files.
func moduleRoots(root string, loaded []*packages.Package) []*packages.Package {
	var out []*packages.Package
	files := 0
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = root
	}
	for _, pkg := range loaded {
		if len(pkg.GoFiles) == 0 || skippedPackage(absRoot, pkg) {
			continue
		}
		files += len(pkg.GoFiles)
		if files > maxFiles {
			break
		}
		out = append(out, pkg)
	}
	slices.SortFunc(out, func(a, b *packages.Package) int { return strings.Compare(a.PkgPath, b.PkgPath) })
	return out
}

// skippedPackage reports whether pkg sits in a directory the scan leaves out.
func skippedPackage(absRoot string, pkg *packages.Package) bool {
	dir := filepath.Dir(pkg.GoFiles[0])
	rel, err := filepath.Rel(absRoot, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return true
	}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if skippedDirs[part] {
			return true
		}
	}
	return false
}

// ignoredTags lists the custom build tags named in the header of the files the load left out for
// their constraints, platform names excluded. Each tag is tried on its own in a later load: the
// go command, not this package, decides which files a tag set selects.
func ignoredTags(ctx context.Context, roots []*packages.Package) []string {
	platform := platformNames(ctx)
	seen := map[string]bool{}
	for _, pkg := range roots {
		for _, name := range pkg.IgnoredFiles {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			for _, tag := range headerTags(name) {
				if !platform[tag] && !strings.HasPrefix(tag, "go1.") && tag != "unix" && tag != "cgo" {
					seen[tag] = true
				}
			}
		}
	}
	tags := make([]string, 0, len(seen))
	for tag := range seen {
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	return tags
}

// headerTags returns the tags of the //go:build line of one Go file, none when it has no line or
// cannot be read: an unreadable file is left for the go command to report.
func headerTags(path string) []string {
	data, err := os.ReadFile(path) // #nosec G304 -- a file the go command listed
	if err != nil {
		return nil
	}
	var tags []string
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return nil
		}
		tags = appendTags(tags, expr)
	}
	return tags
}

// maxConstraintNodes bounds the expression walk for one file (HISS-02).
const maxConstraintNodes = 256

// appendTags adds the tags of expr to tags, walking its tree with an explicit stack.
func appendTags(tags []string, expr constraint.Expr) []string {
	pending := []constraint.Expr{expr}
	for step := 0; len(pending) > 0 && step < maxConstraintNodes; step++ {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch t := current.(type) {
		case *constraint.TagExpr:
			tags = append(tags, t.Tag)
		case *constraint.NotExpr:
			pending = append(pending, t.X)
		case *constraint.AndExpr:
			pending = append(pending, t.X, t.Y)
		case *constraint.OrExpr:
			pending = append(pending, t.X, t.Y)
		}
	}
	return tags
}

// platformNames lists every GOOS and GOARCH value the toolchain knows, from go tool dist list. On
// failure it returns an empty set: a platform name then costs one redundant load, nothing more.
func platformNames(ctx context.Context) map[string]bool {
	out, err := exec.CommandContext(ctx, "go", "tool", "dist", "list").Output() // #nosec G204 -- fixed arguments
	if err != nil {
		return map[string]bool{}
	}
	names := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		goos, goarch, ok := strings.Cut(strings.TrimSpace(line), "/")
		if ok {
			names[goos] = true
			names[goarch] = true
		}
	}
	return names
}
