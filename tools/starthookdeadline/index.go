// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/types"
)

// edge records that a context parameter is passed on as argument arg of a call to callees.
type edge struct {
	param   int
	arg     int
	callees []*types.Func
}

// fnInfo is one function or method declaration: which of its context parameters reach a fixed
// deadline, and where each of them is passed on.
type fnInfo struct {
	reach map[int]bool
	edges []edge
}

// index maps every function and method the module declares with a body to its fnInfo.
type index map[*types.Func]*fnInfo

// buildIndex records every function and method declaration of files.
func buildIndex(prog *program, files []file) index {
	idx := index{}
	for i := range files {
		for _, decl := range files[i].ast.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn, ok := prog.info.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			sig, ok := fn.Type().(*types.Signature)
			if !ok {
				continue
			}
			idx[fn] = analyzeFunc(prog, sig, fd.Body)
		}
	}
	return idx
}

// analyzeFunc finds, for each context parameter, a fixed deadline in body and the calls it is
// passed on to.
func analyzeFunc(prog *program, sig *types.Signature, body *ast.BlockStmt) *fnInfo {
	info := &fnInfo{reach: map[int]bool{}}
	for i, param := range contextParams(sig) {
		res := follow(prog, body, param)
		info.reach[i] = res.deadline
		for _, p := range res.passings {
			info.edges = append(info.edges, edge{param: i, arg: p.arg, callees: p.callees})
		}
	}
	return info
}

// propagate marks a parameter as reaching a fixed deadline when it is passed to a callee
// parameter that does, repeating until nothing changes; each round marks at least one more
// parameter, so the loop ends within one round per parameter (HISS-01: a bounded loop, no recursion).
func (idx index) propagate() {
	rounds := 1
	for _, fn := range idx {
		rounds += len(fn.reach)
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
			if !fn.reach[e.param] && idx.reaching(e.callees, e.arg) != nil {
				fn.reach[e.param] = true
				changed = true
			}
		}
	}
	return changed
}

// reaching returns the first of callees whose parameter arg reaches a fixed deadline, or nil.
func (idx index) reaching(callees []*types.Func, arg int) *types.Func {
	for _, fn := range callees {
		if info := idx[fn]; info != nil && info.reach[arg] {
			return fn
		}
	}
	return nil
}
