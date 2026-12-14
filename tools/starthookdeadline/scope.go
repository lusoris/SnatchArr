// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"go/token"
)

// scope knows the declared types of the variables a function can see: its receiver, its
// parameters, and locals declared with a type or a composite literal. A method call resolves
// only through such a variable or one of its struct fields; on any other receiver it yields no
// callee.
type scope struct {
	f    *file
	ts   *types
	vars map[string]string // variable name -> type key
}

// addFunc records the receiver, the parameters, and the typed locals of one function.
func (s scope) addFunc(recv *ast.FieldList, typ *ast.FuncType, body *ast.BlockStmt) {
	s.addFields(recv)
	s.addFields(typ.Params)
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch d := n.(type) {
		case *ast.ValueSpec:
			s.addValueSpec(d)
		case *ast.AssignStmt:
			s.addLiterals(d)
		}
		return true
	})
}

// addFields records named fields of a receiver or parameter list.
func (s scope) addFields(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		key := typeKey(s.f, field.Type)
		for _, n := range field.Names {
			s.vars[n.Name] = key
		}
	}
}

// addValueSpec records var x T declarations.
func (s scope) addValueSpec(d *ast.ValueSpec) {
	if d.Type == nil {
		return
	}
	key := typeKey(s.f, d.Type)
	for _, n := range d.Names {
		s.vars[n.Name] = key
	}
}

// addLiterals records x := T{...} and x := &T{...}.
func (s scope) addLiterals(d *ast.AssignStmt) {
	if d.Tok != token.DEFINE || len(d.Lhs) != len(d.Rhs) {
		return
	}
	for i, rhs := range d.Rhs {
		if u, ok := rhs.(*ast.UnaryExpr); ok && u.Op == token.AND {
			rhs = u.X
		}
		lit, ok := rhs.(*ast.CompositeLit)
		id, isIdent := d.Lhs[i].(*ast.Ident)
		if ok && isIdent && lit.Type != nil {
			s.vars[id.Name] = typeKey(s.f, lit.Type)
		}
	}
}

// resolve names the index keys a call target may be: a function of the file's package, a
// function of an imported package, or a method on a variable (or a field of one) whose type
// the scope knows.
func (s scope) resolve(fun ast.Expr) []string {
	switch t := fun.(type) {
	case *ast.Ident:
		return []string{s.f.pkg + "." + t.Name}
	case *ast.SelectorExpr:
		if key := s.receiverType(t.X); key != "" {
			return s.ts.methodTargets(key, t.Sel.Name)
		}
		if x, ok := t.X.(*ast.Ident); ok && s.f.imports[x.Name] != "" && s.vars[x.Name] == "" {
			return []string{s.f.imports[x.Name] + "." + t.Sel.Name}
		}
	}
	return nil
}

// receiverType returns the type key of a variable x or of a field x.f, or "".
func (s scope) receiverType(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return s.vars[t.Name]
	case *ast.SelectorExpr:
		if x, ok := t.X.(*ast.Ident); ok && s.vars[x.Name] != "" {
			return s.ts.fieldType(s.vars[x.Name], t.Sel.Name)
		}
	}
	return ""
}
