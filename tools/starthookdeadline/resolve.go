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

// implementers lists the method an interface call may reach on every module type (or pointer to
// it) that implements the interface, sorted by name. A method promoted through an embedded field
// comes as a wrapper, which the walk follows into the field's own method.
func (p *program) implementers(common *ssa.CallCommon) []*ssa.Function {
	iface, ok := common.Value.Type().Underlying().(*types.Interface)
	if !ok || common.Method == nil {
		return nil
	}
	return p.implementersOf(iface, common.Method)
}

// implementersOf is implementers for an interface and one of its methods.
func (p *program) implementersOf(iface *types.Interface, method *types.Func) []*ssa.Function {
	key := implKey{iface: iface, name: method.Id()}
	if cached, hit := p.impls[key]; hit {
		return cached
	}
	var out []*ssa.Function
	for _, named := range p.named {
		ptr := types.NewPointer(named)
		if !types.Implements(ptr, iface) {
			continue
		}
		sel := types.NewMethodSet(ptr).Lookup(method.Pkg(), method.Name())
		if sel == nil {
			continue
		}
		if fn := p.ssa.MethodValue(sel); fn != nil && !slices.Contains(out, fn) {
			out = append(out, fn)
		}
	}
	slices.SortStableFunc(out, func(a, b *ssa.Function) int { return strings.Compare(funcKey(a), funcKey(b)) })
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

// isContext reports whether t is context.Context.
func isContext(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Name() == "Context" && obj.Pkg() != nil && obj.Pkg().Path() == contextPath
}
