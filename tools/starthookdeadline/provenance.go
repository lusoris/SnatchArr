// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// recvTag marks the passing or edge of an interface call whose receiver is parameter param of the
// function the walk started in: types are the module types whose method the passing stands for.
// The zero value (no types) is an edge that stands for no particular receiver.
type recvTag struct {
	param int
	types []*types.Named
}

// matches reports whether the edge can happen when the caller knows the type of its arguments:
// an untagged edge always can, a tagged one unless the caller's value for the receiver is a
// module type other than the edge's.
func (t recvTag) matches(known map[int]*types.Named) bool {
	if len(t.types) == 0 {
		return true
	}
	k := known[t.param]
	if k == nil {
		return true
	}
	return slices.ContainsFunc(t.types, func(n *types.Named) bool { return types.Identical(n, k) })
}

// derefNamed returns the named type of t, through aliases and one pointer; nil for any other type.
func derefNamed(t types.Type) *types.Named {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, _ := t.(*types.Named)
	return named
}

// nonNilNamed wraps n in a slice, empty when n is nil.
func nonNilNamed(n *types.Named) []*types.Named {
	if n == nil {
		return nil
	}
	return []*types.Named{n}
}

// knownNamed returns the named type v was converted to an interface from in its own function.
func knownNamed(v ssa.Value) *types.Named {
	if conc := knownConcrete(v); conc != nil {
		return derefNamed(conc)
	}
	return nil
}

// knownArgs lists, by parameter position of the callee, the arguments of a call whose concrete
// type is known where the call is made: a value converted to an interface in the caller. The
// receiver of an interface call is position 0, as in the methods that implement it.
func knownArgs(common *ssa.CallCommon) map[int]*types.Named {
	var known map[int]*types.Named
	note := func(pos int, v ssa.Value) {
		if n := knownNamed(v); n != nil {
			if known == nil {
				known = map[int]*types.Named{}
			}
			known[pos] = n
		}
	}
	shift := 0
	if common.IsInvoke() {
		note(0, common.Value)
		shift = 1
	}
	for j, a := range common.Args {
		note(j+shift, a)
	}
	return known
}

// rootOf returns the function a walk's start value, a parameter or a captured variable, is part of.
func rootOf(start ssa.Value) *ssa.Function {
	switch t := start.(type) {
	case *ssa.Parameter:
		return t.Parent()
	case *ssa.FreeVar:
		return t.Parent()
	}
	return nil
}

// recvParam returns the position, among the parameters of the function the walk started in, of
// the receiver of an interface call, when that receiver is such a parameter (possibly through
// interface conversions). A receiver of any other origin has no position.
func (w *walker) recvParam(common *ssa.CallCommon) (int, bool) {
	if !common.IsInvoke() || w.root == nil {
		return 0, false
	}
	v := common.Value
	for range maxUnwrap {
		conv, ok := v.(*ssa.ChangeInterface)
		if !ok {
			break
		}
		v = conv.X
	}
	param, ok := v.(*ssa.Parameter)
	if !ok || param.Parent() != w.root {
		return 0, false
	}
	i := slices.Index(w.root.Params, param)
	return i, i >= 0
}

// implementerFuncs lists the functions of implementers.
func implementerFuncs(impls []implementer) []*ssa.Function {
	out := make([]*ssa.Function, 0, len(impls))
	for _, im := range impls {
		out = append(out, im.fn)
	}
	return out
}

// localVar is what the module's code does to one interface-valued local variable: the values
// assigned to it, whether its declaration was seen, and whether it escapes the record.
type localVar struct {
	vals     []bound
	declared bool
	tainted  bool
}

// localOf returns the variable an identifier names when it is an interface-valued local variable
// (not a field, a package variable or a type parameter), nil otherwise.
func localOf(info *types.Info, expr ast.Expr) (*ast.Ident, *types.Var) {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return nil, nil
	}
	v, ok := info.ObjectOf(id).(*types.Var)
	if !ok || v.IsField() || v.Pkg() == nil || v.Parent() == nil || v.Parent() == v.Pkg().Scope() {
		return nil, nil
	}
	if _, isParam := v.Type().(*types.TypeParam); isParam || !types.IsInterface(v.Type()) {
		return nil, nil
	}
	return id, v
}

// localEntry returns the record of v, made on first use.
func (p *program) localEntry(v *types.Var) *localVar {
	if p.local[v] == nil {
		p.local[v] = &localVar{}
	}
	return p.local[v]
}

// recordLocal notes the value assigned to an interface-valued local variable; a nil value only
// declares it. A variable counts as declared only where this record sees its declaration, which
// no parameter, result, range variable or type switch variable has.
func (p *program) recordLocal(info *types.Info, lhs, value ast.Expr) {
	id, v := localOf(info, lhs)
	if v == nil {
		return
	}
	entry := p.localEntry(v)
	if info.Defs[id] == v {
		entry.declared = true
	}
	if value != nil {
		entry.vals = append(entry.vals, bound{info: info, expr: value})
	}
}

// taint marks an interface-valued local variable as one whose values the record does not hold in
// full: its address is taken, it is a range variable, or it is assigned from a call with several
// results or a type assertion.
func (p *program) taint(info *types.Info, expr ast.Expr) {
	if expr == nil {
		return
	}
	if _, v := localOf(info, expr); v != nil {
		p.localEntry(v).tainted = true
	}
}

// narrowReceiver keeps of the implementers of an interface method value x.M the ones for the types
// that x can hold, when x is a local variable that was declared in the module, never has its
// address taken, is no range variable, and every assignment to it has a concrete static type
// (`var s Starter = Safe{}`, `s := Starter(Safe{})`). Anything else leaves them all.
func (p *program) narrowReceiver(info *types.Info, recv ast.Expr, impls []implementer) []implementer {
	held := p.heldTypes(recv, info)
	if len(held) == 0 {
		return impls
	}
	return slices.DeleteFunc(slices.Clone(impls), func(im implementer) bool {
		return !slices.ContainsFunc(im.recvs, func(n *types.Named) bool {
			return slices.ContainsFunc(held, func(h *types.Named) bool { return types.Identical(n, h) })
		})
	})
}

// heldTypes lists the concrete types the local variable recv can hold, nil when that is unknown.
func (p *program) heldTypes(recv ast.Expr, info *types.Info) []*types.Named {
	id, ok := ast.Unparen(recv).(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := info.Uses[id].(*types.Var)
	if !ok {
		return nil
	}
	entry := p.local[v]
	if entry == nil || !entry.declared || entry.tainted || len(entry.vals) == 0 {
		return nil
	}
	var out []*types.Named
	for _, b := range entry.vals {
		n := concreteNamed(b.info, b.expr)
		if n == nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// concreteNamed returns the named type of the value expr has, looking through conversions to an
// interface only: a conversion to a concrete type (Unsafe(safe)) gives that type, not its operand's.
// nil when the static type is an interface or no named type.
func concreteNamed(info *types.Info, expr ast.Expr) *types.Named {
	for range maxUnwrap {
		expr = ast.Unparen(expr)
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 || !info.Types[call.Fun].IsType() || !types.IsInterface(info.TypeOf(call)) {
			break
		}
		expr = call.Args[0]
	}
	t := info.TypeOf(expr)
	if t == nil || types.IsInterface(t) {
		return nil
	}
	return derefNamed(t)
}
