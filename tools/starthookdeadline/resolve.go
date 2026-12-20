// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// implementer is a method an interface call may reach, with the module types it is the method of
// (several when the same function serves more than one).
type implementer struct {
	fn    *ssa.Function
	recvs []*types.Named
}

// implementers lists the method an interface call may reach on every module type (or pointer to
// it) that implements the interface, sorted by name. A method promoted through an embedded field
// comes as a wrapper, which the walk follows into the field's own method. When the call's
// receiver is a value converted to the interface in the same function, only that type's method
// counts; a receiver that arrives through a parameter is narrowed later, at the call site that
// passes a known value for it (recvTag).
func (p *program) implementers(common *ssa.CallCommon) []implementer {
	iface, ok := common.Value.Type().Underlying().(*types.Interface)
	if !ok || common.Method == nil {
		return nil
	}
	if conc := knownConcrete(common.Value); conc != nil {
		if sel := types.NewMethodSet(conc).Lookup(common.Method.Pkg(), common.Method.Name()); sel != nil {
			if fn := p.ssa.MethodValue(sel); fn != nil {
				return []implementer{{fn: fn, recvs: nonNilNamed(derefNamed(conc))}}
			}
		}
	}
	return p.implementersOf(iface, common.Method)
}

// knownConcrete returns the concrete type v was converted from, looking through interface to
// interface conversions, or nil when v is no such conversion.
func knownConcrete(v ssa.Value) types.Type {
	for range maxUnwrap {
		switch t := v.(type) {
		case *ssa.ChangeInterface:
			v = t.X
		case *ssa.MakeInterface:
			return t.X.Type()
		default:
			return nil
		}
	}
	return nil
}

// implementersOf is implementers for an interface and one of its methods.
func (p *program) implementersOf(iface *types.Interface, method *types.Func) []implementer {
	key := implKey{iface: iface, name: method.Id()}
	if cached, hit := p.impls[key]; hit {
		return cached
	}
	var out []implementer
	for _, named := range p.named {
		ptr := types.NewPointer(named)
		if !types.Implements(ptr, iface) {
			continue
		}
		sel := types.NewMethodSet(ptr).Lookup(method.Pkg(), method.Name())
		if sel == nil {
			continue
		}
		fn := p.ssa.MethodValue(sel)
		if fn == nil {
			continue
		}
		if i := slices.IndexFunc(out, func(im implementer) bool { return im.fn == fn }); i >= 0 {
			out[i].recvs = append(out[i].recvs, named)
		} else {
			out = append(out, implementer{fn: fn, recvs: []*types.Named{named}})
		}
	}
	slices.SortStableFunc(out, func(a, b implementer) int { return strings.Compare(funcKey(a.fn), funcKey(b.fn)) })
	p.impls[key] = out
	return out
}

// funcKey names a function "<package path>.<name>" and a method "<package path>.<type>.<name>".
func funcKey(fn *ssa.Function) string {
	obj, ok := fn.Object().(*types.Func)
	if !ok {
		return fn.String()
	}
	return objKey(obj)
}

// objKey names a declared function the way funcKey does.
func objKey(fn *types.Func) string {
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

// carriesContext reports whether a parameter of type t can hold the start context: context.Context
// itself, or an interface of exactly its four methods, named (`type D context.Context`) or not
// (`interface{ context.Context }`). Hook recognition keeps the exact isContext.
func carriesContext(t types.Type) bool {
	if isContext(t) {
		return true
	}
	var iface *types.Interface
	switch u := types.Unalias(t).(type) {
	case *types.Named:
		iface, _ = u.Underlying().(*types.Interface)
	case *types.Interface:
		iface = u
	}
	if iface == nil || iface.NumMethods() != len(contextMethods) {
		return false
	}
	for i := range iface.NumMethods() {
		if !contextMethods[iface.Method(i).Name()] {
			return false
		}
	}
	return true
}

// contextMethods names the methods of context.Context.
var contextMethods = map[string]bool{"Deadline": true, "Done": true, "Err": true, "Value": true}

// isContext reports whether t is context.Context.
func isContext(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Name() == "Context" && obj.Pkg() != nil && obj.Pkg().Path() == contextPath
}
