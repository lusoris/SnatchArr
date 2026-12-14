// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
)

// hookCalls are the fx functions whose first argument is a start hook.
var hookCalls = map[string]bool{"StartHook": true, "StartStopHook": true}

// hookFindings reports the start hooks of f whose context reaches a fixed deadline. Each hook
// resolves calls through the variables of every function that encloses it.
func (idx index) hookFindings(fset *token.FileSet, root string, f *file, ts *types) []Finding {
	fxName := importName(f, fxPath)
	if fxName == "" {
		return nil
	}
	var out []Finding
	var stack []ast.Node
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		if hook := startHook(n, fxName); hook != nil {
			if msg := idx.hookMessage(enclosingScope(f, ts, stack), hook); msg != "" {
				out = append(out, Finding{Pos: position(fset, root, hook.Pos()), Message: msg})
			}
		}
		return true
	})
	return out
}

// enclosingScope builds the scope of every function declaration and literal on stack.
func enclosingScope(f *file, ts *types, stack []ast.Node) scope {
	env := scope{f: f, ts: ts, vars: map[string]string{}}
	for _, n := range stack {
		switch fn := n.(type) {
		case *ast.FuncDecl:
			env.addFunc(fn.Recv, fn.Type, fn.Body)
		case *ast.FuncLit:
			env.addFunc(nil, fn.Type, fn.Body)
		}
	}
	return env
}

// importName returns the local name of path in f, or "" when f does not import it.
func importName(f *file, path string) string {
	for name, p := range f.imports {
		if p == path {
			return name
		}
	}
	return ""
}

// startHook returns the start function of an fx.Hook literal's OnStart field or of an
// fx.StartHook or fx.StartStopHook call, or nil when n is neither.
func startHook(n ast.Node, fxName string) ast.Expr {
	switch t := n.(type) {
	case *ast.CompositeLit:
		return hookLiteralStart(t, fxName)
	case *ast.CallExpr:
		return hookCallStart(t, fxName)
	}
	return nil
}

// hookLiteralStart returns the OnStart value of an fx.Hook literal, or nil.
func hookLiteralStart(lit *ast.CompositeLit, fxName string) ast.Expr {
	if !isFxSelector(lit.Type, fxName, "Hook") {
		return nil
	}
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, isIdent := kv.Key.(*ast.Ident); isIdent && key.Name == "OnStart" {
			return kv.Value
		}
	}
	return nil
}

// hookCallStart returns the start function of an fx.StartHook or fx.StartStopHook call, or nil.
func hookCallStart(call *ast.CallExpr, fxName string) ast.Expr {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !hookCalls[sel.Sel.Name] || !isFxSelector(sel, fxName, sel.Sel.Name) || len(call.Args) == 0 {
		return nil
	}
	return call.Args[0]
}

// isFxSelector reports whether expr is fxName.name.
func isFxSelector(expr ast.Expr, fxName, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == fxName
}

// hookMessage explains how the start hook's context reaches a fixed deadline, or returns "".
func (idx index) hookMessage(env scope, hook ast.Expr) string {
	f := env.f
	lit, ok := hook.(*ast.FuncLit)
	if !ok {
		if idx.reaches(env.resolve(hook), 0) {
			return "fx start hook " + exprName(hook) + " wraps its start context in a fixed deadline; pass the context on as it comes"
		}
		return ""
	}
	params := contextParams(f, lit.Type)
	name, ok := params[0]
	if !ok {
		return ""
	}
	names := aliases(lit.Body, name)
	if wrapsInDeadline(f, lit.Body, names) {
		return "fx start hook wraps its start context in a fixed deadline; pass the context on as it comes"
	}
	for _, p := range passedOn(env, lit.Body, names) {
		if idx.reaches(p.callees, p.arg) {
			return "fx start hook passes its start context to " + p.callees[0] + " (argument " + strconv.Itoa(p.arg+1) +
				"), which wraps it in a fixed deadline; fx already bounds start, so pass the context on as it comes"
		}
	}
	return ""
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

// position renders pos as a root-relative file:line.
func position(fset *token.FileSet, root string, pos token.Pos) string {
	p := fset.Position(pos)
	rel, err := filepath.Rel(root, p.Filename)
	if err != nil {
		rel = p.Filename
	}
	return filepath.ToSlash(rel) + ":" + strconv.Itoa(p.Line)
}
