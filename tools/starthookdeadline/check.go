// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package starthookdeadline finds fx start hooks whose start context reaches a fixed deadline
// through a function the hook calls. fx bounds start with the app's start deadline and passes it
// to every start hook; a shorter fixed deadline on that context fails start on a loaded host
// while the start deadline still has time left (issue 1499).
//
// The Semgrep rule fx-start-hook-fixed-timeout (.semgrep.yml) sees a deadline written inside
// the hook only: Semgrep CE taint is intraprocedural. This check follows the context through
// calls across the packages of the module (review of PR 1516), from the syntax alone:
//
//   - a function call resolves to that function;
//   - a method call x.M or x.f.M resolves through the declared type of x (a receiver,
//     parameter, typed local, or composite-literal local) or of its struct field f;
//   - on an interface type it resolves to M on every module type whose methods cover the
//     interface's own method names.
//
// A method call on a receiver of unknown type (a call result, a map entry) is not followed.
package starthookdeadline

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Bounds of the scan (HISS-02): files read, alias rounds per function, propagation rounds.
const (
	maxFiles       = 20000
	maxAliasRounds = 8
)

const (
	contextPath = "context"
	fxPath      = "go.uber.org/fx"
)

// fixedDeadline names the context constructors that set a fixed deadline.
var fixedDeadline = map[string]bool{
	"WithTimeout":       true,
	"WithDeadline":      true,
	"WithTimeoutCause":  true,
	"WithDeadlineCause": true,
}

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
}

func (f Finding) String() string { return f.Pos + ": " + f.Message }

// file is one parsed source file with its package path and import names.
type file struct {
	pkg     string
	ast     *ast.File
	imports map[string]string // local name -> import path
}

// Scan reports every start hook under root (a module root holding go.mod) whose start context
// reaches a fixed deadline, sorted by position.
func Scan(root string) ([]Finding, error) {
	module, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	files, err := parseModule(fset, root, module)
	if err != nil {
		return nil, err
	}
	ts := collectTypes(files)
	idx := buildIndex(files, ts)
	idx.propagate()
	var out []Finding
	for i := range files {
		out = append(out, idx.hookFindings(fset, root, &files[i], ts)...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pos < out[j].Pos })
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

// parseModule parses every non-test Go file of the module.
func parseModule(fset *token.FileSet, root, module string) ([]file, error) {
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
	parsed, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return file{}, fmt.Errorf("parse %s: %w", path, err)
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
		ipath := strings.Trim(spec.Path.Value, `"`)
		name := ipath[strings.LastIndex(ipath, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = ipath
	}
	return file{pkg: pkg, ast: parsed, imports: imports}, nil
}
