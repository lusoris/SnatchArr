// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

// hookCalls are the fx functions whose first argument is a start hook.
var hookCalls = map[string]bool{"StartHook": true, "StartStopHook": true}

// hookFindings reports the start hooks of pkg whose context reaches a fixed deadline.
func (p *program) hookFindings(pkg *packages.Package) []Finding {
	var out []Finding
	for _, f := range pkg.Syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			if hook := startHook(n, pkg.TypesInfo); hook != nil {
				if msg := p.hookMessage(pkg.TypesInfo, hook); msg != "" {
					out = append(out, p.finding(hook.Pos(), msg))
				}
			}
			return true
		})
	}
	return out
}

// startHook returns the start function of an fx.Hook literal's OnStart field or of an
// fx.StartHook or fx.StartStopHook call, or nil when n is neither. Both are recognized by the
// object they use, so a dot import, an alias and explicit type arguments all match, and a local
// declaration of the same name does not.
func startHook(n ast.Node, info *types.Info) ast.Expr {
	switch t := n.(type) {
	case *ast.CompositeLit:
		return hookLiteralStart(t, info)
	case *ast.CallExpr:
		return hookCallStart(t, info)
	}
	return nil
}

// hookLiteralStart returns the OnStart value of an fx.Hook literal, or nil.
func hookLiteralStart(lit *ast.CompositeLit, info *types.Info) ast.Expr {
	named, ok := types.Unalias(info.TypeOf(lit)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != fxPath || named.Obj().Name() != "Hook" {
		return nil
	}
	for _, el := range lit.Elts {
		kv, isKV := el.(*ast.KeyValueExpr)
		if !isKV {
			continue
		}
		if key, isIdent := kv.Key.(*ast.Ident); isIdent && key.Name == "OnStart" {
			return kv.Value
		}
	}
	return nil
}

// hookCallStart returns the start function of an fx.StartHook or fx.StartStopHook call, or nil.
func hookCallStart(call *ast.CallExpr, info *types.Info) ast.Expr {
	fn, ok := calleeObject(call.Fun, info).(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != fxPath || !hookCalls[fn.Name()] || len(call.Args) == 0 {
		return nil
	}
	return call.Args[0]
}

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

// calleeObject returns the object a call target names: an identifier (also a dot-imported one)
// or the selected name of a qualified identifier or method.
func calleeObject(target ast.Expr, info *types.Info) types.Object {
	switch t := unwrap(target).(type) {
	case *ast.Ident:
		return info.Uses[t]
	case *ast.SelectorExpr:
		return info.Uses[t.Sel]
	}
	return nil
}

// hookMessage explains how the start hook's context reaches a fixed deadline, or returns "". A
// hook written as a variable stands for every value assigned to that variable.
func (p *program) hookMessage(info *types.Info, hook ast.Expr) string {
	for _, b := range p.hookValues(bound{info: info, expr: hook}) {
		if lit, ok := ast.Unparen(b.expr).(*ast.FuncLit); ok {
			if msg := p.literalMessage(lit); msg != "" {
				return msg
			}
			continue
		}
		for _, fn := range p.hookTargets(b.info, b.expr) {
			if p.paramReaches(fn, 0) != nil {
				return "fx start hook " + exprName(hook) + " wraps its start context in a fixed deadline; pass the context on as it comes"
			}
		}
	}
	return ""
}

// bound is an expression with the type information of the package it is written in.
type bound struct {
	info *types.Info
	expr ast.Expr
}

// hookValues lists the values a start hook can be: the expression itself, or for a function-valued
// variable every value assigned to it, followed through variables assigned from variables. A
// variable nothing is assigned to (a parameter, a field) stays as it is and resolves to nothing.
func (p *program) hookValues(first bound) []bound {
	var out []bound
	pending := []bound{first}
	seen := map[*types.Var]bool{}
	for step := 0; len(pending) > 0 && step < maxWalkSteps; step++ {
		cur := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		v := funcVar(cur.info, cur.expr)
		if v == nil || len(p.vars[v]) == 0 {
			out = append(out, cur)
			continue
		}
		if !seen[v] {
			seen[v] = true
			pending = append(pending, p.vars[v]...)
		}
	}
	return out
}

// funcVar returns the variable an identifier or qualified identifier names, or nil.
func funcVar(info *types.Info, expr ast.Expr) *types.Var {
	var obj types.Object
	switch t := unwrap(ast.Unparen(expr)).(type) {
	case *ast.Ident:
		obj = info.Uses[t]
	case *ast.SelectorExpr:
		if info.Selections[t] == nil {
			obj = info.Uses[t.Sel]
		}
	}
	v, ok := obj.(*types.Var)
	if !ok || v.IsField() {
		return nil
	}
	return v
}

// recordAssignments notes the value of every assignment and variable declaration of pkg that
// gives a variable of function type its value, and the facts about interface-valued local
// variables that narrowReceiver needs.
func (p *program) recordAssignments(pkg *packages.Package) {
	info := pkg.TypesInfo
	for _, f := range pkg.Syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			switch t := n.(type) {
			case *ast.AssignStmt:
				p.recordPairs(info, t.Lhs, t.Rhs)
			case *ast.ValueSpec:
				names := make([]ast.Expr, len(t.Names))
				for i, id := range t.Names {
					names[i] = id
				}
				p.recordPairs(info, names, t.Values)
			case *ast.RangeStmt:
				p.taint(info, t.Key)
				p.taint(info, t.Value)
			case *ast.UnaryExpr:
				if t.Op == token.AND {
					p.taint(info, t.X)
				}
			}
			return true
		})
	}
}

// recordPairs notes each value assigned to a function-typed variable, when the two sides pair up,
// and the same for an interface-valued variable. A declaration without values only declares; an
// assignment whose sides do not pair up (a call with several results, a type assertion with ok)
// leaves its variables unknown.
func (p *program) recordPairs(info *types.Info, lhs, rhs []ast.Expr) {
	if len(rhs) == 0 {
		for _, l := range lhs {
			p.recordLocal(info, l, nil)
		}
		return
	}
	if len(lhs) != len(rhs) {
		for _, l := range lhs {
			p.taint(info, l)
		}
		return
	}
	for i, l := range lhs {
		id, ok := l.(*ast.Ident)
		if !ok {
			continue
		}
		v, isVar := info.ObjectOf(id).(*types.Var)
		if !isVar {
			continue
		}
		if _, isFunc := v.Type().Underlying().(*types.Signature); isFunc {
			p.vars[v] = append(p.vars[v], bound{info: info, expr: rhs[i]})
		}
		p.recordLocal(info, l, rhs[i])
	}
}

// literalMessage is hookMessage for a hook written as a function literal.
func (p *program) literalMessage(lit *ast.FuncLit) string {
	fn := p.lits[lit]
	if fn == nil || len(fn.Params) == 0 || !isContext(fn.Params[0].Type()) || fn.Params[0].Name() == "_" {
		return ""
	}
	res := p.follow(fn.Params[0])
	if res.deadline {
		return "fx start hook wraps its start context in a fixed deadline; pass the context on as it comes"
	}
	for _, ps := range res.passings {
		if p.idx.reachesAt(ps.callee, ps.arg, ps.known) {
			return "fx start hook passes its start context to " + funcKey(ps.callee) + " (argument " + strconv.Itoa(ps.position) +
				"), which wraps it in a fixed deadline; fx already bounds start, so pass the context on as it comes"
		}
	}
	return ""
}

// hookTargets names the functions a start hook that is not a literal may be: a function, a method
// through its receiver (a promoted one as its wrapper), or for an interface method, that method
// on every module type that implements the interface, narrowed when the receiver is a local
// variable with known values (narrowReceiver).
func (p *program) hookTargets(info *types.Info, hook ast.Expr) []*ssa.Function {
	switch t := unwrap(hook).(type) {
	case *ast.Ident:
		if fn, ok := info.Uses[t].(*types.Func); ok {
			return nonNil(p.ssa.FuncValue(fn))
		}
	case *ast.SelectorExpr:
		sel := info.Selections[t]
		if sel == nil {
			if fn, ok := info.Uses[t.Sel].(*types.Func); ok {
				return nonNil(p.ssa.FuncValue(fn))
			}
			return nil
		}
		if sel.Kind() != types.MethodVal {
			return nil
		}
		if iface, isIface := sel.Recv().Underlying().(*types.Interface); isIface {
			if m, ok := sel.Obj().(*types.Func); ok {
				return implementerFuncs(p.narrowReceiver(info, t.X, p.implementersOf(iface, m)))
			}
			return nil
		}
		return nonNil(p.ssa.MethodValue(sel))
	}
	return nil
}

// nonNil wraps fn in a slice, empty when fn is nil.
func nonNil(fn *ssa.Function) []*ssa.Function {
	if fn == nil {
		return nil
	}
	return []*ssa.Function{fn}
}

// paramReaches returns the function whose fixed deadline the source parameter n of fn reaches, or
// nil. A declared function answers from the index; a wrapper is followed into the function it
// stands for.
func (p *program) paramReaches(fn *ssa.Function, n int) *ssa.Function {
	if fn.Signature.Recv() != nil {
		n++
	}
	if p.idx.reaches(fn, n) {
		return fn
	}
	if !isWrapper(fn) || n >= len(fn.Params) {
		return nil
	}
	res := p.follow(fn.Params[n])
	if res.deadline {
		return fn
	}
	for _, ps := range res.passings {
		if p.idx.reachesAt(ps.callee, ps.arg, ps.known) {
			return ps.callee
		}
	}
	return nil
}

// finding places msg at pos as a root-relative file:line.
func (p *program) finding(pos token.Pos, msg string) Finding {
	return newFinding(p.fset, p.root, pos, msg)
}

// maxSelectorDepth bounds the selector chain exprName renders (HISS-02).
const maxSelectorDepth = 16

// exprName renders an identifier or a selector chain (a.b.c) for a message, in a bounded loop.
func exprName(expr ast.Expr) string {
	name := ""
	for range maxSelectorDepth {
		switch t := expr.(type) {
		case *ast.Ident:
			return t.Name + name
		case *ast.SelectorExpr:
			name = "." + t.Sel.Name + name
			expr = t.X
		default:
			return "(expression)" + name
		}
	}
	return "(expression)" + name
}
