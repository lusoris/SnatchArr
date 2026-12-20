// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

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

// maxFiles bounds the files of the module packages one load covers and the Go files the tag
// discovery walks; more is an error, never a partial scan (HISS-02).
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
	impls map[implKey][]implementer
	rets  map[*ssa.Function]map[int][]int // function -> parameter -> results derived from it
	vars  map[*types.Var][]bound          // function-valued variables -> values assigned to them
	local map[*types.Var]*localVar        // interface-valued local variables -> their assignments
	caps  caps                            // analysis limits and the first one that was hit
}

// implKey names an interface method for the implementer cache.
type implKey struct {
	iface *types.Interface
	name  string
}

// loadProgram loads the module under root for tgt and builds its SSA form. A package of the
// module's scanned directories, or a dependency of one, that does not load is an error: its types
// would be unreliable. A package in a directory the scan leaves out may fail to load unnoticed.
func loadProgram(ctx context.Context, root string, tgt target) (*program, error) {
	release, err := acquireLoad(ctx)
	if err != nil {
		return nil, err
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
		return nil, fmt.Errorf("load packages for %s/%s: %w", tgt.goos, tgt.goarch, err)
	}
	if err = ctx.Err(); err != nil {
		return nil, fmt.Errorf("load packages: %w", err)
	}
	if err = packageErrors(includedPackages(root, loaded)); err != nil {
		return nil, err
	}
	roots, err := moduleRoots(root, loaded, maxFiles)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("no Go packages under %s", root)
	}
	prog, ssaPkgs := ssautil.Packages(roots, ssa.BuilderMode(0))
	if err = buildSSA(ctx, prog); err != nil {
		return nil, err
	}
	p := &program{fset: fset, root: root, ssa: prog, pkgs: roots, impls: map[implKey][]implementer{}}
	p.index(ssaPkgs)
	return p, nil
}

// buildWorkers bounds the packages whose SSA form is built at once (HISS-06).
const buildWorkers = 4

// buildSSA builds the SSA form of every package of prog, buildWorkers at a time, and stops taking
// packages when ctx ends: ssa.Program.Build does not look at a context, so a scan cancelled during
// it would keep its load slot until every package was built. The packages already under way
// finish, at most buildWorkers of them, then the error of ctx is returned and the caller gives the
// load slot back. The loop is bounded by the number of packages of prog (HISS-02).
func buildSSA(ctx context.Context, prog *ssa.Program) error {
	slots := make(chan struct{}, buildWorkers)
	var wg sync.WaitGroup
	for _, pkg := range prog.AllPackages() {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			pkg.Build()
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("build SSA: %w", err)
	}
	return nil
}

// targetEnv is the environment of one load: the caller's, for the target platform.
func targetEnv(tgt target) []string {
	return append(os.Environ(), "GOOS="+tgt.goos, "GOARCH="+tgt.goarch, "CGO_ENABLED=0", "GOFLAGS=-mod=readonly")
}

// satisfies reports whether the load builds files that need tag: its platform names, its custom
// tags, the release tags of the toolchain and unix; cgo is off.
func (t target) satisfies(tag string) bool {
	switch {
	case tag == t.goos || tag == t.goarch:
		return true
	case tag == "unix":
		return t.goos != "windows" && t.goos != "plan9" && t.goos != "js" && t.goos != "wasip1"
	case strings.HasPrefix(tag, "go1."):
		return slices.Contains(build.Default.ReleaseTags, tag)
	}
	return slices.Contains(t.tags, tag)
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

// includedPackages drops the packages that sit in a directory the scan leaves out; a package
// without Go files stays, so that its load error is still seen.
func includedPackages(root string, loaded []*packages.Package) []*packages.Package {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = root
	}
	var out []*packages.Package
	for _, pkg := range loaded {
		if len(pkg.GoFiles) == 0 || !skippedPackage(absRoot, pkg) {
			out = append(out, pkg)
		}
	}
	return out
}

// moduleRoots keeps the packages that live under root (the module being scanned), without the
// ones in directories the scan leaves out. More than limit files is an error: a clean result over
// a prefix of the module would pass for a complete scan.
func moduleRoots(root string, loaded []*packages.Package, limit int) ([]*packages.Package, error) {
	var out []*packages.Package
	files := 0
	for _, pkg := range includedPackages(root, loaded) {
		if len(pkg.GoFiles) == 0 {
			continue
		}
		files += len(pkg.GoFiles)
		if files > limit {
			return nil, fmt.Errorf("module under %s has more than %d Go files; the scan would cover only part of it", root, limit)
		}
		out = append(out, pkg)
	}
	slices.SortFunc(out, func(a, b *packages.Package) int { return strings.Compare(a.PkgPath, b.PkgPath) })
	return out, nil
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

// discoverTags lists the custom build tags named in the //go:build line of any Go file under
// root outside the skipped directories and nested modules, platform names excluded. It walks the
// tree itself: a directory whose only files carry a tag is absent from a load without that tag,
// so the loads cannot report it. Each tag is tried on its own, and all together, in a later load:
// the go command, not this package, decides which files a tag set selects.
func discoverTags(ctx context.Context, root string) (tagScan, error) {
	platform, err := platformNames(ctx)
	if err != nil {
		return tagScan{}, fmt.Errorf("discover build tags: %w", err)
	}
	seen := map[string]bool{}
	var constraints []fileConstraint
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if d.IsDir() {
			return visitDir(root, path, d.Name())
		}
		if !isScannedFile(path, d) {
			return nil
		}
		if files++; files > maxFiles {
			return fmt.Errorf("more than %d Go files under %s", maxFiles, root)
		}
		if expr := headerExpr(path); expr != nil {
			addCustomTags(seen, platform, appendTags(nil, expr))
			constraints = append(constraints, fileConstraint{path: path, expr: expr})
		}
		return nil
	})
	if err != nil {
		return tagScan{}, fmt.Errorf("discover build tags: %w", err)
	}
	tags := make([]string, 0, len(seen))
	for tag := range seen {
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	return tagScan{tags: tags, files: constraints, platform: platform}, nil
}

// isScannedFile reports whether the tag walk reads the entry: a regular non-test Go file.
func isScannedFile(path string, d fs.DirEntry) bool {
	return strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") && regularFile(path, d)
}

// tagScan is what the walk under the root found: the custom tags, the //go:build line of every
// file that has one, and the platform names.
type tagScan struct {
	tags     []string
	files    []fileConstraint
	platform map[string]bool
}

// fileConstraint is the //go:build expression of one file.
type fileConstraint struct {
	path string
	expr constraint.Expr
}

// addCustomTags adds the tags that are neither platform names nor release or toolchain tags.
func addCustomTags(seen, platform map[string]bool, tags []string) {
	for _, tag := range tags {
		if customTag(platform, tag) {
			seen[tag] = true
		}
	}
}

// customTag reports whether tag is one the caller of the go command sets: not a platform name,
// a release tag, unix or cgo (which the scan switches off).
func customTag(platform map[string]bool, tag string) bool {
	return !platform[tag] && !strings.HasPrefix(tag, "go1.") && tag != "unix" && tag != "cgo"
}

// visitDir decides whether the tag walk enters dir: not the skipped directories, the ones the go
// command ignores (a leading dot or underscore), or a nested module.
func visitDir(root, path, name string) error {
	if path == root {
		return nil
	}
	if skippedDirs[name] || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return filepath.SkipDir
	}
	if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
		return filepath.SkipDir
	}
	return nil
}

// headerExpr returns the build constraint of one Go file, nil when it has none, it does not parse,
// or the file cannot be read: the go command reports what it cannot use. A //go:build line wins;
// without one, the legacy // +build lines of the header apply, all of which must hold.
func headerExpr(path string) constraint.Expr {
	data, err := os.ReadFile(path) // #nosec G304 -- a file found by the walk under the scan root
	if err != nil {
		return nil
	}
	var legacy []constraint.Expr
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		switch {
		case constraint.IsGoBuild(line):
			expr, err := constraint.Parse(line)
			if err != nil {
				return nil
			}
			return expr
		case constraint.IsPlusBuild(line):
			if expr, err := constraint.Parse(line); err == nil {
				legacy = append(legacy, expr)
			}
		}
	}
	return andAll(legacy)
}

// andAll joins exprs with and; no expression gives nil.
func andAll(exprs []constraint.Expr) constraint.Expr {
	if len(exprs) == 0 {
		return nil
	}
	out := exprs[0]
	for _, e := range exprs[1:] {
		out = &constraint.AndExpr{X: out, Y: e}
	}
	return out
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

// regularFile reports whether the walk entry is a regular file, or a symlink to one: reading a
// named pipe, a socket or a device named x.go would block with no writer, and a check of ctx
// before the read is no deadline on it. An entry that cannot be examined is left out.
func regularFile(path string, d fs.DirEntry) bool {
	if d.Type().IsRegular() {
		return true
	}
	if d.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// platformNames lists every GOOS and GOARCH value the toolchain knows, from go tool dist list. A
// failure is an error: without the names a platform tag in a //go:build line would count as a
// custom tag, and a load would set linux and windows together.
func platformNames(ctx context.Context) (map[string]bool, error) {
	out, err := exec.CommandContext(ctx, "go", "tool", "dist", "list").Output() // #nosec G204 -- fixed arguments
	return parsePlatforms(out, err)
}

// parsePlatforms reads the output of go tool dist list; err is the error of the command. An error
// or an output without a GOOS/GOARCH line is an error.
func parsePlatforms(out []byte, err error) (map[string]bool, error) {
	if err != nil {
		return nil, fmt.Errorf("go tool dist list: %w", err)
	}
	names := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		goos, goarch, ok := strings.Cut(strings.TrimSpace(line), "/")
		if ok {
			names[goos] = true
			names[goarch] = true
		}
	}
	if len(names) == 0 {
		return nil, errors.New("go tool dist list: no platforms listed")
	}
	return names, nil
}
