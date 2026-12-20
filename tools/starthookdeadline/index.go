// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/types"
	"slices"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

// edge records that a context parameter is passed on as parameter arg of callee.
type edge struct {
	param  int
	callee *ssa.Function
	arg    int
	recv   recvTag              // the receiver of the interface call this edge stands for
	known  map[int]*types.Named // callee parameters whose value is known at the call
}

// fnInfo is one function or method declaration: which of its context parameters reach a fixed
// deadline, and where each of them is passed on.
type fnInfo struct {
	reach  map[int]bool
	direct map[int]bool // the parameter reaches a fixed deadline inside the function itself
	edges  []edge
}

// index maps every function and method the module declares with a body to its fnInfo. Parameter
// numbers are positions in ssa.Function.Params, which counts a method's receiver first.
type index map[*ssa.Function]*fnInfo

// index records the functions, methods, function literals and named types of the module.
func (p *program) index(ssaPkgs []*ssa.Package) {
	p.lits = map[ast.Node]*ssa.Function{}
	p.idx = index{}
	p.vars = map[*types.Var][]bound{}
	p.local = map[*types.Var]*localVar{}
	for _, pkg := range p.pkgs {
		p.recordAssignments(pkg)
	}
	for i, sp := range ssaPkgs {
		if sp == nil {
			continue
		}
		p.named = append(p.named, namedTypes(p.pkgs[i])...)
		for _, fn := range moduleFuncs(p.ssa, sp) {
			p.idx[fn] = &fnInfo{reach: map[int]bool{}, direct: map[int]bool{}}
			p.addLits(fn)
		}
		if init := sp.Func("init"); init != nil {
			p.addLits(init)
		}
	}
}

// maxFunctions bounds the functions one walk visits (HISS-02).
const maxFunctions = 1 << 22

// addLits maps the function literals nested in fn to their SSA functions, breadth first.
func (p *program) addLits(fn *ssa.Function) {
	pending := []*ssa.Function{fn}
	for step := 0; len(pending) > 0 && step < maxFunctions; step++ {
		cur := pending[0]
		pending = pending[1:]
		for _, anon := range cur.AnonFuncs {
			if syn := anon.Syntax(); syn != nil {
				p.lits[syn] = anon
			}
			pending = append(pending, anon)
		}
	}
}

// moduleFuncs lists the functions and methods sp declares with a body.
func moduleFuncs(prog *ssa.Program, sp *ssa.Package) []*ssa.Function {
	var out []*ssa.Function
	for _, m := range sp.Members {
		switch t := m.(type) {
		case *ssa.Function:
			if isSource(t) {
				out = append(out, t)
			}
		case *ssa.Type:
			out = append(out, methodsOf(prog, t.Type())...)
		}
	}
	return out
}

// methodsOf lists the source methods declared on T and *T; a generic type's methods are the
// generic functions every instance calls into (originOf).
func methodsOf(prog *ssa.Program, t types.Type) []*ssa.Function {
	if types.IsInterface(t) {
		return nil
	}
	named, ok := t.(*types.Named)
	if !ok {
		return nil
	}
	var out []*ssa.Function
	for m := range named.Methods() {
		if fn := prog.FuncValue(m); fn != nil && isSource(fn) {
			out = append(out, fn)
		}
	}
	return out
}

// isSource reports whether fn is a declared function or method with a body.
func isSource(fn *ssa.Function) bool {
	if fn.Synthetic != "" || len(fn.Blocks) == 0 {
		return false
	}
	_, ok := fn.Syntax().(*ast.FuncDecl)
	return ok
}

// namedTypes lists the non-generic, non-interface named types the package declares, at package
// level or inside functions, and the instances of its generic types (Box[int]) that it names.
func namedTypes(pkg *packages.Package) []*types.Named {
	var out []*types.Named
	for _, obj := range pkg.TypesInfo.Defs {
		tn, ok := obj.(*types.TypeName)
		if !ok || tn.IsAlias() {
			continue
		}
		if named, isNamed := tn.Type().(*types.Named); isNamed && named.TypeParams().Len() == 0 && !types.IsInterface(named) {
			out = append(out, named)
		}
	}
	out = append(out, instanceTypes(pkg)...)
	slices.SortFunc(out, func(a, b *types.Named) int { return cmp.Compare(a.String(), b.String()) })
	return slices.CompactFunc(out, func(a, b *types.Named) bool { return types.Identical(a, b) })
}

// instanceTypes lists the concrete instances of generic types that pkg names. An instance that
// still has a type parameter among its arguments, as Box[T] has inside a generic function, is no
// type a value can have.
func instanceTypes(pkg *packages.Package) []*types.Named {
	var out []*types.Named
	for _, inst := range pkg.TypesInfo.Instances {
		named, ok := types.Unalias(inst.Type).(*types.Named)
		if !ok || types.IsInterface(named) {
			continue
		}
		args := named.TypeArgs()
		concrete := true
		for i := range args.Len() {
			concrete = concrete && !containsTypeParam(args.At(i))
		}
		if concrete {
			out = append(out, named)
		}
	}
	return out
}

// containsTypeParam reports whether t is, or is built from, a type parameter, to a bounded depth.
func containsTypeParam(t types.Type) bool {
	pending := []types.Type{t}
	for step := 0; len(pending) > 0 && step < maxConstraintNodes; step++ {
		cur := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, ok := cur.(*types.TypeParam); ok {
			return true
		}
		pending = append(pending, components(cur)...)
	}
	return false
}

// components lists the types a composite type is built from.
func components(t types.Type) []types.Type {
	switch u := t.(type) {
	case *types.Pointer:
		return []types.Type{u.Elem()}
	case *types.Slice:
		return []types.Type{u.Elem()}
	case *types.Array:
		return []types.Type{u.Elem()}
	case *types.Chan:
		return []types.Type{u.Elem()}
	case *types.Map:
		return []types.Type{u.Key(), u.Elem()}
	case *types.Named:
		var out []types.Type
		for i := range u.TypeArgs().Len() {
			out = append(out, u.TypeArgs().At(i))
		}
		return out
	}
	return nil
}

// analyze finds, for each context parameter of every indexed function, a fixed deadline and the
// calls it is passed on to, then propagates reach through those calls.
func (p *program) analyze(ctx context.Context) error {
	if err := p.summarize(ctx); err != nil {
		return err
	}
	for fn, info := range p.idx {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("analyze: %w", err)
		}
		for i, param := range fn.Params {
			if !carriesContext(param.Type()) || param.Name() == "" || param.Name() == "_" {
				continue
			}
			res := p.follow(param)
			info.reach[i] = res.deadline
			info.direct[i] = res.deadline
			for _, ps := range res.passings {
				info.edges = append(info.edges, edge{param: i, callee: ps.callee, arg: ps.arg, recv: ps.recv, known: ps.known})
			}
		}
	}
	p.idx.propagate()
	return nil
}

// propagate marks a parameter as reaching a fixed deadline when it is passed to a callee
// parameter that does, repeating until nothing changes; each round marks at least one more
// parameter, so the loop ends within one round per parameter (HISS-01: a bounded loop, no recursion).
func (idx index) propagate() {
	rounds := 1
	for _, fn := range idx {
		rounds += len(fn.edges)
	}
	for range rounds {
		if !idx.propagateOnce() {
			return
		}
	}
}

// propagateOnce runs one propagation round and reports whether it marked a parameter.
func (idx index) propagateOnce() bool {
	changed := false
	for _, fn := range idx {
		for _, e := range fn.edges {
			if !fn.reach[e.param] && idx.reachesAt(e.callee, e.arg, e.known) {
				fn.reach[e.param] = true
				changed = true
			}
		}
	}
	return changed
}

// reaches reports whether parameter arg of callee reaches a fixed deadline.
func (idx index) reaches(callee *ssa.Function, arg int) bool {
	info := idx[originOf(callee)]
	return info != nil && info.reach[arg]
}

// reachesAt is reaches for a call that knows the type of some of its arguments. Where the callee
// calls an interface method on one of its parameters, each of its edges for that call stands for
// one implementing type; an edge whose type differs from the known argument is dropped, and any
// other edge counts as reach says. Deeper callees are answered by reach, the conservative way.
func (idx index) reachesAt(callee *ssa.Function, arg int, known map[int]*types.Named) bool {
	info := idx[originOf(callee)]
	if info == nil || !info.reach[arg] {
		return false
	}
	if len(known) == 0 || info.direct[arg] {
		return true
	}
	for _, e := range info.edges {
		if e.param == arg && e.recv.matches(known) && idx.reaches(e.callee, e.arg) {
			return true
		}
	}
	return false
}
