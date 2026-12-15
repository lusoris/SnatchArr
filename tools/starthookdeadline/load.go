// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// stubs are the checked stand-ins for the standard packages the check reads types of: context,
// so that context.Context has a type, and time, which its signatures use. Only the declarations
// the check and its callers need are present; a selector on anything else resolves to nothing.
var stubs = []struct{ path, src string }{
	{"time", `package time
type Duration int64
const (
	Nanosecond Duration = 1
	Microsecond = 1000 * Nanosecond
	Millisecond = 1000 * Microsecond
	Second = 1000 * Millisecond
	Minute = 60 * Second
	Hour = 60 * Minute
)
type Time struct{ ns int64 }
`},
	{"context", `package context
import "time"
type Context interface {
	Deadline() (deadline time.Time, ok bool)
	Done() <-chan struct{}
	Err() error
	Value(key any) any
}
type CancelFunc func()
type CancelCauseFunc func(cause error)
func Background() Context { panic(0) }
func TODO() Context { panic(0) }
func WithCancel(parent Context) (Context, CancelFunc) { panic(0) }
func WithCancelCause(parent Context) (Context, CancelCauseFunc) { panic(0) }
func WithTimeout(parent Context, timeout time.Duration) (Context, CancelFunc) { panic(0) }
func WithTimeoutCause(parent Context, timeout time.Duration, cause error) (Context, CancelFunc) { panic(0) }
func WithDeadline(parent Context, d time.Time) (Context, CancelFunc) { panic(0) }
func WithDeadlineCause(parent Context, d time.Time, cause error) (Context, CancelFunc) { panic(0) }
func WithValue(parent Context, key, val any) Context { panic(0) }
func WithoutCancel(parent Context) Context { panic(0) }
func Cause(c Context) error { panic(0) }
`},
}

// program is the type-checked module: the facts go/types recorded for every file, and the named
// types the module declares (the candidates of interface dispatch), in package order.
type program struct {
	info  *types.Info
	named []*types.Named
}

// importer hands out packages that are already checked; it never checks a package itself, so a
// lookup cannot recurse. A path it does not hold gets an empty package, marked complete.
type importer struct {
	pkgs map[string]*types.Package
}

// Import implements types.Importer.
func (im importer) Import(path string) (*types.Package, error) {
	if pkg := im.pkgs[path]; pkg != nil {
		return pkg, nil
	}
	pkg := types.NewPackage(path, packageName(path))
	pkg.MarkComplete()
	im.pkgs[path] = pkg
	return pkg, nil
}

// packageName guesses the package name of an import path outside the module: the last element,
// without a major-version element, a .vN suffix, or a go- prefix.
func packageName(path string) string {
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if len(parts) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = parts[len(parts)-2]
	}
	if i := strings.Index(name, ".v"); i > 0 {
		name = name[:i]
	}
	name = strings.TrimPrefix(name, "go-")
	return strings.NewReplacer("-", "_", ".", "_").Replace(name)
}

// check type-checks the stubs, then the module packages in dependency order. Type errors are
// expected (packages outside the module are empty) and do not stop the check; an import cycle
// between module packages does.
func check(fset *token.FileSet, files []file) (*program, error) {
	info := &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	im := importer{pkgs: map[string]*types.Package{}}
	conf := types.Config{Importer: im, Error: func(error) {}}
	for _, s := range stubs {
		parsed, err := parser.ParseFile(fset, s.path+".stub.go", s.src, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s stub: %w", s.path, err)
		}
		pkg, _ := conf.Check(s.path, fset, []*ast.File{parsed}, info)
		im.pkgs[s.path] = pkg
	}
	byPkg, order, err := packageOrder(files)
	if err != nil {
		return nil, err
	}
	prog := &program{info: info}
	for _, path := range order {
		pkg, _ := conf.Check(path, fset, byPkg[path], info)
		im.pkgs[path] = pkg
		prog.named = append(prog.named, namedTypes(pkg)...)
	}
	return prog, nil
}

// namedTypes lists the non-generic named types declared at package level of pkg.
func namedTypes(pkg *types.Package) []*types.Named {
	var out []*types.Named
	for _, name := range pkg.Scope().Names() {
		tn, ok := pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok || tn.IsAlias() {
			continue
		}
		if named, isNamed := tn.Type().(*types.Named); isNamed && named.TypeParams().Len() == 0 {
			out = append(out, named)
		}
	}
	return out
}

// packageOrder groups files by package path and sorts the module packages so that every package
// comes after the module packages it imports (Kahn's algorithm, a bounded loop).
func packageOrder(files []file) (map[string][]*ast.File, []string, error) {
	byPkg := map[string][]*ast.File{}
	imports := map[string]map[string]bool{}
	for i := range files {
		f := &files[i]
		byPkg[f.pkg] = append(byPkg[f.pkg], f.ast)
		if imports[f.pkg] == nil {
			imports[f.pkg] = map[string]bool{}
		}
		for _, p := range f.imports {
			imports[f.pkg][p] = true
		}
	}
	order := topoOrder(byPkg, imports)
	if len(order) != len(byPkg) {
		return nil, nil, fmt.Errorf("import cycle among %d module packages", len(byPkg)-len(order))
	}
	return byPkg, order, nil
}

// topoOrder lists the packages of byPkg with every package after the module packages it imports;
// packages on an import cycle are left out.
func topoOrder(byPkg map[string][]*ast.File, imports map[string]map[string]bool) []string {
	pending, users := moduleEdges(byPkg, imports)
	var ready, order []string
	for pkg := range byPkg {
		if pending[pkg] == 0 {
			ready = append(ready, pkg)
		}
	}
	slices.Sort(ready)
	for len(ready) > 0 && len(order) < len(byPkg) {
		pkg := ready[0]
		ready = ready[1:]
		order = append(order, pkg)
		for _, user := range users[pkg] {
			pending[user]--
			if pending[user] == 0 {
				ready = append(ready, user)
			}
		}
	}
	return order
}

// moduleEdges counts, per package, the module packages it imports, and lists the importers of each.
func moduleEdges(byPkg map[string][]*ast.File, imports map[string]map[string]bool) (map[string]int, map[string][]string) {
	pending := map[string]int{}
	users := map[string][]string{}
	for pkg, ds := range imports {
		for d := range ds {
			if _, inModule := byPkg[d]; inModule && d != pkg {
				pending[pkg]++
				users[d] = append(users[d], pkg)
			}
		}
	}
	for d := range users {
		slices.Sort(users[d])
	}
	return pending, users
}
