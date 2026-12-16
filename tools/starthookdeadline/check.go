// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package starthookdeadline finds fx start hooks whose start context reaches a fixed deadline
// through a function the hook calls. fx bounds start with the app's start deadline and passes it
// to every start hook; a shorter fixed deadline on that context fails start on a loaded host
// while the start deadline still has time left (issue 1499). The Semgrep rule
// fx-start-hook-fixed-timeout (.semgrep.yml) sees a deadline written inside the hook only.
//
// Each build-constrained variant is type-checked with go/types in dependency order, without the go
// command: context and time are small checked stubs, every other package outside the module is
// an empty package, so selectors on it resolve to nothing. Calls resolve by object identity:
// functions, methods through their receiver's type and struct fields, and interface methods to
// that method on every module type that implements the interface. The variables holding a start
// context are followed in source order through assignments, nested blocks and closures, and
// through the context results of WithCancel, WithCancelCause, WithValue, errgroup.WithContext
// and signal.NotifyContext. Not followed: contexts stored in struct fields, maps or channels,
// calls through function values, and methods of types declared outside the module.
package starthookdeadline

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// maxFiles bounds the files one scan reads (HISS-02).
const maxFiles = 20000

const (
	contextPath  = "context"
	errgroupPath = "golang.org/x/sync/errgroup"
	fxPath       = "go.uber.org/fx"
	signalPath   = "os/signal"
)

// skippedDirs are never scanned: dependencies, fixtures, the SPA, and generated code.
var skippedDirs = map[string]bool{
	"node_modules": true,
	"testdata":     true,
	"vendor":       true,
	"web":          true,
}

// Finding is one start hook whose context reaches a fixed deadline.
type Finding struct {
	Pos     string
	Message string

	file      string
	line, col int
}

func (f Finding) String() string { return f.Pos + ": " + f.Message }

// file is one parsed source file with its package path, imports, and build expression.
type file struct {
	pkg       string
	ast       *ast.File
	imports   map[string]string // local name -> import path
	buildExpr constraint.Expr
}

// scanResult carries the outcome of the scan goroutine.
type scanResult struct {
	findings []Finding
	err      error
}

// Scan reports every start hook under root (a module root holding go.mod) whose start context
// reaches a fixed deadline, sorted by file, line and column. It returns ctx's error when ctx ends
// first, also while a file read is pending.
func Scan(ctx context.Context, root string) ([]Finding, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", root, err)
	}
	done := make(chan scanResult, 1)
	go func() {
		findings, err := scan(ctx, root)
		done <- scanResult{findings: findings, err: err}
	}()
	select {
	case res := <-done:
		return res.findings, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("scan %s: %w", root, ctx.Err())
	}
}

// scan parses and type-checks the module under root and collects the findings of every file.
func scan(ctx context.Context, root string) ([]Finding, error) {
	module, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	files, err := parseModule(ctx, fset, root, module)
	if err != nil {
		return nil, err
	}
	sets, err := variantSets(files)
	if err != nil {
		return nil, fmt.Errorf("build variants: %w", err)
	}
	var out []Finding
	seen := map[string]bool{}
	for _, variant := range sets {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("scan %s: %w", root, err)
		}
		found, err := scanVariant(fset, root, variant)
		if err != nil {
			return nil, fmt.Errorf("scan variant: %w", err)
		}
		for _, finding := range found {
			if key := finding.String(); !seen[key] {
				seen[key] = true
				out = append(out, finding)
			}
		}
	}
	slices.SortFunc(out, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.col, b.col))
	})
	return out, nil
}

// scanVariant checks one build-consistent file set and collects its hook findings.
func scanVariant(fset *token.FileSet, root string, files []file) ([]Finding, error) {
	prog, err := check(fset, files)
	if err != nil {
		return nil, fmt.Errorf("type-check variant: %w", err)
	}
	idx := buildIndex(prog, files)
	idx.propagate()
	var out []Finding
	for i := range files {
		out = append(out, idx.hookFindings(prog, fset, root, &files[i])...)
	}
	return out, nil
}

// modulePath reads the module line of root/go.mod.
func modulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod")) // #nosec G304 -- the module root the caller names
	if err != nil {
		return "", fmt.Errorf("read go.mod: %w", err)
	}
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`), nil
		}
	}
	return "", fmt.Errorf("go.mod under %s has no module line", root)
}

// parseModule parses every non-test Go file of the module, checking ctx before each file.
func parseModule(ctx context.Context, fset *token.FileSet, root, module string) ([]file, error) {
	var files []file
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipDir(path, root, d.Name())
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if len(files) >= maxFiles {
			return fmt.Errorf("more than %d Go files under %s", maxFiles, root)
		}
		f, err := parseFile(fset, root, module, path)
		if err != nil {
			return err
		}
		files = append(files, f)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", root, err)
	}
	return files, nil
}

// skipDir returns fs.SkipDir for directories the scan leaves out, nested modules included.
func skipDir(path, root, name string) error {
	if path == root {
		return nil
	}
	if skippedDirs[name] || strings.HasPrefix(name, ".") {
		return fs.SkipDir
	}
	if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
		return fs.SkipDir
	}
	return nil
}

// parseFile parses one file and records its package path and import names.
func parseFile(fset *token.FileSet, root, module, path string) (file, error) {
	parsed, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return file{}, fmt.Errorf("parse %s: %w", path, err)
	}
	buildExpr, err := fileBuildExpr(parsed)
	if err != nil {
		return file{}, fmt.Errorf("build constraint in %s: %w", path, err)
	}
	rel, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil {
		return file{}, fmt.Errorf("relative path of %s: %w", path, err)
	}
	pkg := module
	if rel != "." {
		pkg = module + "/" + filepath.ToSlash(rel)
	}
	imports := map[string]string{}
	for _, spec := range parsed.Imports {
		ipath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return file{}, fmt.Errorf("import path in %s: %w", path, err)
		}
		name := ipath[strings.LastIndex(ipath, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = ipath
	}
	return file{pkg: pkg, ast: parsed, imports: imports, buildExpr: buildExpr}, nil
}

// newFinding places msg at pos as a root-relative file:line.
func newFinding(fset *token.FileSet, root string, pos token.Pos, msg string) Finding {
	p := fset.Position(pos)
	rel, err := filepath.Rel(root, p.Filename)
	if err != nil {
		rel = p.Filename
	}
	rel = filepath.ToSlash(rel)
	return Finding{Pos: rel + ":" + strconv.Itoa(p.Line), Message: msg, file: rel, line: p.Line, col: p.Column}
}
