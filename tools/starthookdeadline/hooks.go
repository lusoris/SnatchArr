// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
)

// hookCalls are the fx functions whose first argument is a start hook.
var hookCalls = map[string]bool{"StartHook": true, "StartStopHook": true}

// hookFindings reports the start hooks of f whose context reaches a fixed deadline.
func (idx index) hookFindings(prog *program, fset *token.FileSet, root string, f *file) []Finding {
	if importName(f, fxPath) == "" {
		return nil
	}
	var out []Finding
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if hook := startHook(n, prog.info); hook != nil {
			if msg := idx.hookMessage(prog, hook); msg != "" {
				out = append(out, newFinding(fset, root, hook.Pos(), msg))
			}
		}
		return true
	})
	return out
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
	if !isFxSelector(lit.Type, info, "Hook") {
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
func hookCallStart(call *ast.CallExpr, info *types.Info) ast.Expr {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !hookCalls[sel.Sel.Name] || !isFxSelector(sel, info, sel.Sel.Name) || len(call.Args) == 0 {
		return nil
	}
	return call.Args[0]
}

// isFxSelector reports whether expr selects name from the imported Fx package.
func isFxSelector(expr ast.Expr, info *types.Info, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pkg, ok := info.Uses[x].(*types.PkgName)
	return ok && pkg.Imported().Path() == fxPath
}

// hookMessage explains how the start hook's context reaches a fixed deadline, or returns "".
func (idx index) hookMessage(prog *program, hook ast.Expr) string {
	lit, ok := ast.Unparen(hook).(*ast.FuncLit)
	if !ok {
		if idx.reaching(prog.callees(hook), 0) != nil {
			return "fx start hook " + exprName(hook) + " wraps its start context in a fixed deadline; pass the context on as it comes"
		}
		return ""
	}
	param := hookContext(prog, lit)
	if param == nil {
		return ""
	}
	res := follow(prog, lit.Body, param)
	if res.deadline {
		return "fx start hook wraps its start context in a fixed deadline; pass the context on as it comes"
	}
	for _, p := range res.passings {
		if fn := idx.reaching(p.callees, p.arg); fn != nil {
			return "fx start hook passes its start context to " + funcKey(fn) + " (argument " + strconv.Itoa(p.position) +
				"), which wraps it in a fixed deadline; fx already bounds start, so pass the context on as it comes"
		}
	}
	return ""
}

// hookContext returns the first parameter of a hook literal when it is a named context.Context.
func hookContext(prog *program, lit *ast.FuncLit) types.Object {
	if lit.Type.Params == nil || len(lit.Type.Params.List) == 0 || len(lit.Type.Params.List[0].Names) == 0 {
		return nil
	}
	obj := prog.info.Defs[lit.Type.Params.List[0].Names[0]]
	if obj == nil || obj.Name() == "_" || !isContext(obj.Type()) {
		return nil
	}
	return obj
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
