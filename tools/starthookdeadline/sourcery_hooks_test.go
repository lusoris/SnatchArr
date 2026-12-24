// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// hookDiscoveryFixtures holds one module per accepted hook-discovery thread; each fails on the
// code before the fix. Lines that end in "// want" carry exactly one finding.
var hookDiscoveryFixtures = map[string]map[string]string{
	// A hook function that a range clause or a call with several results gives its value is
	// reported as unresolved; one assigned from a literal or a function still resolves.
	"unresolved-hook-values": {"app.go": reviewHeader + boundedHelper + `
func pick() (func(context.Context) error, error) { return bounded, nil }

func ok(ctx context.Context) error { return ctx.Err() }

func register(lc fx.Lifecycle, all []func(context.Context) error) {
	for _, h := range all {
		lc.Append(fx.Hook{OnStart: h}) // want
	}
	m, err := pick()
	_ = err
	lc.Append(fx.Hook{OnStart: m}) // want
	var clean func(context.Context) error = ok
	lc.Append(fx.Hook{OnStart: clean})
	var viaCall func(context.Context) error = bounded
	lc.Append(fx.Hook{OnStart: viaCall}) // want
}
`, "go.mod": reviewMod},
	// An OnStart field assignment of an fx.Hook value is a start hook, through a value or a
	// pointer; an OnStop assignment and an OnStart of another type are not.
	"onstart-assignment": {"app.go": reviewHeader + boundedHelper + `
type other struct{ OnStart func(context.Context) error }

func register(lc fx.Lifecycle) {
	var h fx.Hook
	h.OnStart = func(ctx context.Context) error { return bounded(ctx) } // want
	lc.Append(h)

	p := &fx.Hook{}
	p.OnStart = bounded // want
	lc.Append(*p)

	var s fx.Hook
	s.OnStart = func(ctx context.Context) error { return ctx.Err() }
	lc.Append(s)

	var stop fx.Hook
	stop.OnStop = func(ctx context.Context) error { return bounded(ctx) }
	lc.Append(stop)

	var o other
	o.OnStart = func(ctx context.Context) error { return bounded(ctx) }
	_ = o
}
`, "go.mod": reviewMod},
}

// TestScanHookDiscovery replays hookDiscoveryFixtures: findings on the "// want" lines only.
func TestScanHookDiscovery(t *testing.T) {
	t.Parallel()
	for name, files := range hookDiscoveryFixtures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := scanTargets(testContext(t), writeModule(t, files), fixtureTargets)
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			var have []string
			for _, f := range got {
				have = append(have, f.Pos)
			}
			if want := reviewWant(files); !slices.Equal(have, want) {
				t.Fatalf("Scan() = %v, want findings at %v", got, want)
			}
		})
	}
}

// TestHookValuesLimit covers the step cap: a chain that fits is resolved, one step more is an
// error and never a shorter list.
func TestHookValuesLimit(t *testing.T) {
	t.Parallel()
	const src = `package a

var a, b, c, d func()

func init() {
	d = func() {}
	c = d
	b = c
	a = b
}

var hook = a
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "a.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err = (&types.Config{}).Check("a", fset, []*ast.File{file}, info); err != nil {
		t.Fatalf("check: %v", err)
	}
	p := &program{vars: map[*types.Var][]bound{}, local: map[*types.Var]*localVar{}}
	p.recordAssignments(&packages.Package{Syntax: []*ast.File{file}, TypesInfo: info})
	var start ast.Expr
	ast.Inspect(file, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok && vs.Names[0].Name == "hook" {
			start = vs.Values[0]
		}
		return true
	})
	// a -> b -> c -> d -> literal: five values to pop, the first four resolve to the next.
	got, err := p.hookValues(bound{info: info, expr: start}, 5)
	if err != nil || len(got) != 1 {
		t.Fatalf("hookValues(limit 5) = %v, %v; want one value, no error", got, err)
	}
	got, err = p.hookValues(bound{info: info, expr: start}, 4)
	if err == nil || !strings.Contains(err.Error(), "more than 4 steps") || got != nil {
		t.Fatalf("hookValues(limit 4) = %v, %v; want an error and no values", got, err)
	}
}
