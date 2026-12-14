// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
)

// edge records that a context parameter is passed on as argument arg of a call whose
// callees (index keys) the name resolves to.
type edge struct {
	param   int
	arg     int
	callees []string
}

// fnInfo is one function or method declaration: which of its context parameters reach a fixed
// deadline, and where each of them is passed on.
type fnInfo struct {
	reach map[int]bool
	edges []edge
}

// index maps "<package path>.<name>" to functions and "<package path>.<type>.<name>" to
// methods of the module.
type index map[string][]*fnInfo

// buildIndex records every function and method declaration of files.
func buildIndex(files []file, ts *types) index {
	idx := index{}
	for i := range files {
		f := &files[i]
		for _, decl := range f.ast.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := f.pkg + "." + fd.Name.Name
			if recv := receiverKey(f, fd); recv != "" {
				key = recv + "." + fd.Name.Name
			}
			env := scope{f: f, ts: ts, vars: map[string]string{}}
			env.addFunc(fd.Recv, fd.Type, fd.Body)
			idx[key] = append(idx[key], analyzeFunc(env, fd.Type, fd.Body))
		}
	}
	return idx
}

// analyzeFunc finds, for each context parameter, a fixed deadline in body and the calls it is
// passed on to.
func analyzeFunc(env scope, typ *ast.FuncType, body *ast.BlockStmt) *fnInfo {
	f := env.f
	info := &fnInfo{reach: map[int]bool{}}
	for i, name := range contextParams(f, typ) {
		names := aliases(body, name)
		info.reach[i] = wrapsInDeadline(f, body, names)
		for _, c := range passedOn(env, body, names) {
			info.edges = append(info.edges, edge{param: i, arg: c.arg, callees: c.callees})
		}
	}
	return info
}

// contextParams maps parameter positions to the names of the named context.Context parameters.
func contextParams(f *file, typ *ast.FuncType) map[int]string {
	out := map[int]string{}
	if typ.Params == nil {
		return out
	}
	pos := 0
	for _, field := range typ.Params.List {
		isCtx := isContextType(f, field.Type)
		for _, name := range field.Names {
			if isCtx && name.Name != "_" {
				out[pos] = name.Name
			}
			pos++
		}
		if len(field.Names) == 0 {
			pos++
		}
	}
	return out
}

// isContextType reports whether expr names context.Context through the file's context import.
func isContextType(f *file, expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Context" {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && f.imports[x.Name] == contextPath
}

// aliases returns name and every variable body assigns it to, directly or through another
// alias, within maxAliasRounds rounds.
func aliases(body *ast.BlockStmt, name string) map[string]bool {
	names := map[string]bool{name: true}
	for range maxAliasRounds {
		before := len(names)
		ast.Inspect(body, func(n ast.Node) bool {
			addAliases(n, names)
			return true
		})
		if len(names) == before {
			break
		}
	}
	return names
}

// addAliases adds the left side of an assignment or declaration whose right side is a name in names.
func addAliases(n ast.Node, names map[string]bool) {
	var lhs, rhs []ast.Expr
	switch s := n.(type) {
	case *ast.AssignStmt:
		lhs, rhs = s.Lhs, s.Rhs
	case *ast.ValueSpec:
		rhs = s.Values
		for _, id := range s.Names {
			lhs = append(lhs, id)
		}
	default:
		return
	}
	if len(lhs) != len(rhs) {
		return
	}
	for i, r := range rhs {
		if isName(r, names) {
			if id, ok := lhs[i].(*ast.Ident); ok && id.Name != "_" {
				names[id.Name] = true
			}
		}
	}
}

// isName reports whether expr is an identifier in names.
func isName(expr ast.Expr, names map[string]bool) bool {
	id, ok := expr.(*ast.Ident)
	return ok && names[id.Name]
}

// wrapsInDeadline reports whether body passes a name in names as the parent of a fixed deadline.
func wrapsInDeadline(f *file, body ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if ok && isFixedDeadline(f, call) && len(call.Args) > 0 && isName(call.Args[0], names) {
			found = true
		}
		return !found
	})
	return found
}

// isFixedDeadline reports whether call is context.WithTimeout, WithDeadline, or a Cause variant.
func isFixedDeadline(f *file, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !fixedDeadline[sel.Sel.Name] {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && f.imports[x.Name] == contextPath
}

// passing is one call argument position that receives a name in names.
type passing struct {
	arg     int
	callees []string
}

// passedOn lists the calls in body that receive a name in names, with the argument position.
func passedOn(env scope, body ast.Node, names map[string]bool) []passing {
	var out []passing
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		callees := env.resolve(call.Fun)
		for j, a := range call.Args {
			if isName(a, names) && len(callees) > 0 {
				out = append(out, passing{arg: j, callees: callees})
			}
		}
		return true
	})
	return out
}

// propagate marks a parameter as reaching a fixed deadline when it is passed to a callee
// parameter that does, repeating until nothing changes; each round marks at least one more
// parameter, so the loop ends within one round per parameter (HISS-01: a bounded loop, no recursion).
func (idx index) propagate() {
	rounds := 1
	for _, fns := range idx {
		for _, fn := range fns {
			rounds += len(fn.reach)
		}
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
	for _, fns := range idx {
		for _, fn := range fns {
			for _, e := range fn.edges {
				if !fn.reach[e.param] && idx.reaches(e.callees, e.arg) {
					fn.reach[e.param] = true
					changed = true
				}
			}
		}
	}
	return changed
}

// reaches reports whether parameter arg of any of callees reaches a fixed deadline.
func (idx index) reaches(callees []string, arg int) bool {
	for _, key := range callees {
		for _, fn := range idx[key] {
			if fn.reach[arg] {
				return true
			}
		}
	}
	return false
}
