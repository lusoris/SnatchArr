// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"errors"
	"go/ast"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

// hookBody is the hook the fixtures below mark with "// want".
const hookBody = `
var hook = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return bounded(ctx)
}}
`

// loadReviewFixtures holds one module per accepted thread of the loading round.
var loadReviewFixtures = map[string]reviewCase{
	// Thread 4993246969: a file behind a legacy // +build line only is found by the tag walk.
	"legacy-build-line": {files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"go.mod": reviewMod,
		"old.go": "// +build alpha\n\n" + reviewHeader + boundedHelper + hookBody,
	}},
	// Several legacy lines all hold; the file needs a and b, and d unset, which no load has.
	"legacy-build-gap": {err: "build tag set the scan does not load", files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"ab.go":  "// +build a\n// +build b,!d\n\npackage app\n\nvar _ = 2\n",
		"d.go":   "//go:build d\n\npackage app\n\nvar _ = 3\n",
		"go.mod": reviewMod,
	}},
	// A //go:build line wins over a legacy line that disagrees with it.
	"go-build-wins": {files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"go.mod": reviewMod,
		"mix.go": "//go:build alpha\n// +build beta\n\n" + reviewHeader + boundedHelper + hookBody,
	}},
	// Thread 4993246999: a negated release tag newer than the toolchain holds, so the file needs
	// alpha and beta and no d; the loads do not select that.
	"newer-release-tag-gap": {err: "build tag set the scan does not load", files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"ab.go":  "//go:build !go1.99 && a && b && !d\n\npackage app\n\nvar _ = 2\n",
		"d.go":   "//go:build d\n\npackage app\n\nvar _ = 3\n",
		"go.mod": reviewMod,
	}},
	// A negated newer release tag is true on this toolchain: the file is built and scanned.
	"newer-release-tag-built": {files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"go.mod": reviewMod,
		"new.go": "//go:build !go1.99 && alpha\n\n" + reviewHeader + boundedHelper + hookBody,
	}},
	// An old release tag is true; a newer one is false, so the file is not built.
	"newer-release-tag-excluded": {files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"go.mod": reviewMod,
		"old.go": "//go:build go1.1 && alpha\n\n" + reviewHeader + boundedHelper + hookBody,
		"fut.go": "//go:build go1.99 && alpha\n\npackage app\n\nfunc broken( {\n",
	}},
}

// TestScanLoadReview replays the loading-round fixtures against the findings marked "// want".
func TestScanLoadReview(t *testing.T) {
	t.Parallel()
	for name, tc := range loadReviewFixtures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			targets := tc.targets
			if len(targets) == 0 {
				targets = fixtureTargets
			}
			got, err := scanTargets(testContext(t), writeModule(t, tc.files), targets)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("Scan() err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			var have []string
			for _, f := range got {
				have = append(have, f.Pos)
			}
			if want := reviewWant(tc.files); !slices.Equal(have, want) {
				t.Fatalf("Scan() = %v, want findings at %v", got, want)
			}
		})
	}
}

// TestHeaderExpr covers the build constraint read from a file header: //go:build, legacy lines,
// both, neither, and a line after the package clause.
func TestHeaderExpr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, src string
		want      string // the expression as text, "" for none
	}{
		{"go:build", "//go:build a && b\n\npackage p\n", "a && b"},
		{"legacy", "// +build a,b\n\npackage p\n", "a && b"},
		{"legacy lines are anded", "// +build a\n// +build b c\n\npackage p\n", "a && (b || c)"},
		{"go:build wins", "//go:build a\n// +build b\n\npackage p\n", "a"},
		{"none", "package p\n", ""},
		{"after package clause", "package p\n\n// +build a\n", ""},
		{"malformed legacy line is ignore", "// +build !!a\n// +build b\n\npackage p\n", "ignore && b"},
		{"bad go:build", "//go:build a &&\n\npackage p\n", ""},
	}
	for _, tc := range cases {
		path := filepath.Join(t.TempDir(), "f.go")
		writeFile(t, path, tc.src)
		got := ""
		if expr := headerExpr(path); expr != nil {
			got = expr.String()
		}
		if got != tc.want {
			t.Errorf("%s: headerExpr() = %q, want %q", tc.name, got, tc.want)
		}
	}
	if andAll(nil) != nil {
		t.Error("andAll(nil) != nil")
	}
	one := &constraint.TagExpr{Tag: "x"}
	if got := andAll([]constraint.Expr{one}); got != constraint.Expr(one) {
		t.Errorf("andAll(one) = %v, want the expression itself", got)
	}
}

// TestSatisfiesReleaseTags covers the release tags: the toolchain's are true, newer ones false.
func TestSatisfiesReleaseTags(t *testing.T) {
	t.Parallel()
	tgt := target{goos: "linux", goarch: "amd64"}
	cases := []struct {
		tag  string
		want bool
	}{
		{"go1.1", true},
		{"go1.21", true},
		{"go1.99", false},
		{"go1.999999", false},
		{"go1.", false},
		{"go2.0", false},
	}
	for _, tc := range cases {
		if got := tgt.satisfies(tc.tag); got != tc.want {
			t.Errorf("satisfies(%q) = %v, want %v", tc.tag, got, tc.want)
		}
	}
}

// buildProgram makes a program of n small packages with function bodies, none built yet.
func buildProgram(t *testing.T, n int) (*ssa.Program, []*ssa.Package) {
	t.Helper()
	fset := token.NewFileSet()
	prog := ssa.NewProgram(fset, ssa.BuilderMode(0))
	pkgs := make([]*ssa.Package, 0, n)
	for i := range n {
		name := "p" + string(rune('a'+i))
		file, err := parser.ParseFile(fset, name+".go", "package "+name+"\nfunc F() int { x := 1; return x }\n", 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Implicits: map[ast.Node]types.Object{}, Scopes: map[ast.Node]*types.Scope{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		conf := types.Config{Importer: importer.Default()}
		tpkg, err := conf.Check(name, fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		pkgs = append(pkgs, prog.CreatePackage(tpkg, []*ast.File{file}, info, true))
	}
	return prog, pkgs
}

// built reports whether the SSA body of the package's F exists.
func built(pkg *ssa.Package) bool { return len(pkg.Func("F").Blocks) > 0 }

// TestBuildSSA covers the cancellable build: an ended context builds nothing and returns its
// error; a live one builds every package; no package is a valid input.
func TestBuildSSA(t *testing.T) {
	t.Parallel()
	prog, pkgs := buildProgram(t, 9)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := buildSSA(ctx, prog); !errors.Is(err, context.Canceled) {
		t.Fatalf("buildSSA(ended) err = %v, want context.Canceled", err)
	}
	for _, pkg := range pkgs {
		if built(pkg) {
			t.Errorf("buildSSA(ended) built %s", pkg.Pkg.Path())
		}
	}
	if err := buildSSA(t.Context(), prog); err != nil {
		t.Fatalf("buildSSA() err = %v", err)
	}
	for _, pkg := range pkgs {
		if !built(pkg) {
			t.Errorf("buildSSA() left %s unbuilt", pkg.Pkg.Path())
		}
	}
	empty := ssa.NewProgram(token.NewFileSet(), ssa.BuilderMode(0))
	if err := buildSSA(t.Context(), empty); err != nil {
		t.Errorf("buildSSA(no packages) err = %v", err)
	}
}
