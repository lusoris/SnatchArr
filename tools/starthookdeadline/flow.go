// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/types"
	"maps"
)

// fixedDeadline names the context constructors that set a fixed deadline.
var fixedDeadline = map[string]bool{
	"WithTimeout":       true,
	"WithDeadline":      true,
	"WithTimeoutCause":  true,
	"WithDeadlineCause": true,
}

// derived maps import path and function name to the result position that holds a child of the
// first argument: a child of a start context is a start context. context.WithoutCancel is absent.
var derived = map[string]map[string]int{
	contextPath:  {"WithCancel": 0, "WithCancelCause": 0, "WithValue": 0},
	errgroupPath: {"WithContext": 1},
	signalPath:   {"NotifyContext": 0},
}

// passing is one call argument position that receives a start context.
type passing struct {
	arg      int
	position int
	callees  []*types.Func
}

// flowResult is what one walk found: a fixed deadline on a start context, and the calls that
// receive one.
type flowResult struct {
	deadline bool
	passings []passing
}

// flow walks a function body in source order with the set of variables that hold the start
// context. Each block and closure works on its own copy of the set: a block's set at its end
// joins the enclosing set, a closure's set is dropped.
type flow struct {
	prog      *program
	sets      []map[types.Object]bool
	nodes     []ast.Node
	res       flowResult
	loopHeads map[ast.Node]map[types.Object]bool
	changed   bool
}

// follow walks body with the start context held by start and reports what it reaches.
func follow(prog *program, body *ast.BlockStmt, start types.Object) flowResult {
	f := &flow{prog: prog, loopHeads: map[ast.Node]map[types.Object]bool{}}
	for range f.roundBound(body) {
		f.sets = []map[types.Object]bool{{start: true}}
		f.nodes = nil
		f.res = flowResult{}
		f.changed = false
		f.walk(body)
		if !f.changed {
			break
		}
	}
	return f.res
}

// roundBound bounds loop-header propagation by the number of loops and variable definitions.
func (f *flow) roundBound(body *ast.BlockStmt) int {
	loops := 0
	ast.Inspect(body, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			loops++
		}
		return true
	})
	return 1 + loops*len(f.prog.info.Defs)
}

// walk visits a function body once in source order using the current loop-header bindings.
func (f *flow) walk(body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			f.leave(f.nodes[len(f.nodes)-1])
			f.nodes = f.nodes[:len(f.nodes)-1]
			return true
		}
		f.nodes = append(f.nodes, n)
		f.enter(n)
		return true
	})
}

// current is the set of the innermost block or closure.
func (f *flow) current() map[types.Object]bool { return f.sets[len(f.sets)-1] }

// enter opens a copy of the set for a block or closure and checks each call against the set.
func (f *flow) enter(n ast.Node) {
	switch t := n.(type) {
	case *ast.BlockStmt:
		f.sets = append(f.sets, maps.Clone(f.current()))
		if len(f.nodes) > 1 {
			f.mergeLoopHead(f.nodes[len(f.nodes)-2])
		}
	case *ast.FuncLit:
		f.sets = append(f.sets, maps.Clone(f.current()))
	case *ast.CallExpr:
		f.call(t)
	}
}

// leave closes a block (its set joins the enclosing one) or a closure (its set is dropped), and
// applies an assignment or declaration once its right side has been walked.
func (f *flow) leave(n ast.Node) {
	switch t := n.(type) {
	case *ast.BlockStmt:
		end := f.current()
		f.sets = f.sets[:len(f.sets)-1]
		for obj := range end {
			f.current()[obj] = true
		}
	case *ast.FuncLit:
		f.sets = f.sets[:len(f.sets)-1]
	case *ast.ForStmt, *ast.RangeStmt:
		f.recordLoopHead(n)
	case *ast.AssignStmt:
		f.assign(t.Lhs, t.Rhs)
	case *ast.ValueSpec:
		lhs := make([]ast.Expr, len(t.Names))
		for i, id := range t.Names {
			lhs[i] = id
		}
		f.assign(lhs, t.Values)
	}
}

// mergeLoopHead adds bindings found on a prior back edge when entering a loop body.
func (f *flow) mergeLoopHead(parent ast.Node) {
	for obj := range f.loopHeads[parent] {
		f.current()[obj] = true
	}
}

// recordLoopHead records bindings on the loop back edge for the next analysis round.
func (f *flow) recordLoopHead(loop ast.Node) {
	if f.loopHeads[loop] == nil {
		f.loopHeads[loop] = map[types.Object]bool{}
	}
	for obj := range f.current() {
		if !f.loopHeads[loop][obj] {
			f.loopHeads[loop][obj] = true
			f.changed = true
		}
	}
}

// call records a fixed deadline on a start context and every argument that passes one on.
func (f *flow) call(call *ast.CallExpr) {
	if fixedDeadline[f.prog.packageCall(call, contextPath)] && len(call.Args) > 0 && f.tracked(call.Args[0]) {
		f.res.deadline = true
	}
	callees := f.prog.callees(call.Fun)
	if len(callees) == 0 {
		return
	}
	for j, a := range call.Args {
		if f.tracked(a) {
			arg := j
			if f.prog.methodExpr(call.Fun) {
				if j == 0 {
					continue
				}
				arg--
			}
			f.res.passings = append(f.res.passings, passing{arg: arg, position: j + 1, callees: callees})
		}
	}
}

// tracked reports whether expr is a variable that holds the start context.
func (f *flow) tracked(expr ast.Expr) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && f.current()[f.prog.info.Uses[id]]
}

// assign updates the set for lhs = rhs: a target receiving a start context or a child of one
// joins the set, any other target leaves it.
func (f *flow) assign(lhs, rhs []ast.Expr) {
	held := make([]bool, len(lhs))
	switch {
	case len(lhs) == len(rhs):
		for i, r := range rhs {
			held[i] = f.tracked(r) || f.childAt(r) == 0
		}
	case len(rhs) == 1:
		if k := f.childAt(rhs[0]); k >= 0 && k < len(lhs) {
			held[k] = true
		}
	}
	for i, l := range lhs {
		obj := f.target(l)
		if obj == nil {
			continue
		}
		if held[i] {
			f.current()[obj] = true
		} else {
			delete(f.current(), obj)
		}
	}
}

// childAt returns the result position of expr that holds a child of a start context, or -1.
func (f *flow) childAt(expr ast.Expr) int {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) == 0 || !f.tracked(call.Args[0]) {
		return -1
	}
	for path, fns := range derived {
		if k, isChild := fns[f.prog.packageCall(call, path)]; isChild {
			return k
		}
	}
	return -1
}

// target returns the variable an assignment target names, or nil.
func (f *flow) target(expr ast.Expr) types.Object {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	if obj := f.prog.info.Defs[id]; obj != nil {
		return obj
	}
	return f.prog.info.Uses[id]
}
