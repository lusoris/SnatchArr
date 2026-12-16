// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
)

// maxUnwrap bounds the parentheses and type-argument lists unwrap strips (HISS-02).
const maxUnwrap = 16

// unwrap strips parentheses and type-argument lists from a call target, in a bounded loop.
func unwrap(expr ast.Expr) ast.Expr {
	for range maxUnwrap {
		switch t := expr.(type) {
		case *ast.ParenExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		default:
			return expr
		}
	}
	return expr
}

// callees names the functions and methods of the module a call target or function value may be:
// a function, a method through its receiver's type, or for an interface method, that method on
// every module type that implements the interface. A local variable of function type yields none.
func (p *program) callees(target ast.Expr) []*types.Func {
	switch t := unwrap(target).(type) {
	case *ast.Ident:
		if fn, ok := p.info.Uses[t].(*types.Func); ok {
			return []*types.Func{fn.Origin()}
		}
	case *ast.SelectorExpr:
		if sel := p.info.Selections[t]; sel != nil {
			if sel.Kind() == types.FieldVal {
				return nil
			}
			return p.methodTargets(sel)
		}
		if fn, ok := p.info.Uses[t.Sel].(*types.Func); ok {
			return []*types.Func{fn.Origin()}
		}
	}
	return nil
}

// methodExpr reports whether a call target needs its receiver argument skipped.
func (p *program) methodExpr(target ast.Expr) bool {
	sel, ok := unwrap(target).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection := p.info.Selections[sel]
	return selection != nil && selection.Kind() == types.MethodExpr
}

// methodTargets resolves a method selection: the method itself on a concrete receiver, or the
// method of that name on every module type (or pointer to it) that implements the interface.
func (p *program) methodTargets(sel *types.Selection) []*types.Func {
	m, ok := sel.Obj().(*types.Func)
	if !ok {
		return nil
	}
	iface, isIface := sel.Recv().Underlying().(*types.Interface)
	if !isIface {
		return []*types.Func{m.Origin()}
	}
	var out []*types.Func
	for _, named := range p.named {
		if types.IsInterface(named) {
			continue
		}
		if !types.Implements(named, iface) && !types.Implements(types.NewPointer(named), iface) {
			continue
		}
		obj, _, _ := types.LookupFieldOrMethod(named, true, m.Pkg(), m.Name())
		if fn, isFunc := obj.(*types.Func); isFunc && !slices.Contains(out, fn.Origin()) {
			out = append(out, fn.Origin())
		}
	}
	slices.SortFunc(out, func(a, b *types.Func) int { return strings.Compare(funcKey(a), funcKey(b)) })
	return out
}

// funcKey names a function "<package path>.<name>" and a method "<package path>.<type>.<name>".
func funcKey(fn *types.Func) string {
	prefix := ""
	if fn.Pkg() != nil {
		prefix = fn.Pkg().Path() + "."
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return prefix + fn.Name()
	}
	recv := sig.Recv().Type()
	if ptr, isPtr := recv.(*types.Pointer); isPtr {
		recv = ptr.Elem()
	}
	if named, isNamed := recv.(*types.Named); isNamed {
		return prefix + named.Obj().Name() + "." + fn.Name()
	}
	return prefix + fn.Name()
}

// isContext reports whether t is context.Context.
func isContext(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Name() == "Context" && obj.Pkg() != nil && obj.Pkg().Path() == contextPath
}

// contextParams maps parameter positions of sig to its context.Context parameters, unnamed and
// blank ones excluded.
func contextParams(sig *types.Signature) map[int]*types.Var {
	out := map[int]*types.Var{}
	for i := range sig.Params().Len() {
		v := sig.Params().At(i)
		if isContext(v.Type()) && v.Name() != "" && v.Name() != "_" {
			out[i] = v
		}
	}
	return out
}

// packageCall returns the name of the function call invokes when it is a selector on an import of
// path, or "".
func (p *program) packageCall(call *ast.CallExpr, path string) string {
	sel, ok := unwrap(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	pkg, ok := p.info.Uses[x].(*types.PkgName)
	if !ok || pkg.Imported().Path() != path {
		return ""
	}
	return sel.Sel.Name
}
