// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"go/ast"
	"sort"
)

// typeRef is a type expression with the file whose imports name its packages.
type typeRef struct {
	f    *file
	expr ast.Expr
}

// types holds the declarations method calls resolve through: interface method names, method
// names per named type, and struct field types. Keys are "<package path>.<type name>".
type types struct {
	ifaces     map[string][]string
	methodSets map[string]map[string]bool
	fields     map[string]map[string]typeRef
}

// collectTypes records the type declarations and method names of files.
func collectTypes(files []file) *types {
	ts := &types{ifaces: map[string][]string{}, methodSets: map[string]map[string]bool{}, fields: map[string]map[string]typeRef{}}
	for i := range files {
		f := &files[i]
		for _, decl := range f.ast.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				ts.addTypeSpecs(f, d)
			case *ast.FuncDecl:
				ts.addMethod(f, d)
			}
		}
	}
	return ts
}

// addTypeSpecs records the interfaces and struct types a declaration defines.
func (ts *types) addTypeSpecs(f *file, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		s, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		key := f.pkg + "." + s.Name.Name
		switch t := s.Type.(type) {
		case *ast.InterfaceType:
			ts.ifaces[key] = interfaceMethods(t)
		case *ast.StructType:
			ts.fields[key] = structFields(f, t)
		}
	}
}

// interfaceMethods lists the method names an interface declares itself (embedded ones excluded).
func interfaceMethods(t *ast.InterfaceType) []string {
	var names []string
	for _, m := range t.Methods.List {
		if _, isFunc := m.Type.(*ast.FuncType); isFunc {
			for _, n := range m.Names {
				names = append(names, n.Name)
			}
		}
	}
	return names
}

// structFields maps the named fields of a struct to their types.
func structFields(f *file, t *ast.StructType) map[string]typeRef {
	out := map[string]typeRef{}
	for _, field := range t.Fields.List {
		for _, n := range field.Names {
			out[n.Name] = typeRef{f: f, expr: field.Type}
		}
	}
	return out
}

// addMethod records a method name on its receiver type.
func (ts *types) addMethod(f *file, d *ast.FuncDecl) {
	recv := receiverKey(f, d)
	if recv == "" {
		return
	}
	if ts.methodSets[recv] == nil {
		ts.methodSets[recv] = map[string]bool{}
	}
	ts.methodSets[recv][d.Name.Name] = true
}

// receiverKey returns the type key of a method's receiver, or "" for a function.
func receiverKey(f *file, d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	return typeKey(f, d.Recv.List[0].Type)
}

// typeKey names the declared type of expr ("<package path>.<name>"), through one pointer or
// one type-argument list; "" when expr names no declared type.
func typeKey(f *file, expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch t := expr.(type) {
	case *ast.IndexExpr:
		expr = t.X
	case *ast.IndexListExpr:
		expr = t.X
	}
	switch t := expr.(type) {
	case *ast.Ident:
		return f.pkg + "." + t.Name
	case *ast.SelectorExpr:
		if x, ok := t.X.(*ast.Ident); ok && f.imports[x.Name] != "" {
			return f.imports[x.Name] + "." + t.Sel.Name
		}
	}
	return ""
}

// methodTargets names the index keys of method name on a receiver of type key: the type's own
// method, or for an interface, that method on every module type whose methods cover the interface.
func (ts *types) methodTargets(key, name string) []string {
	iface, isIface := ts.ifaces[key]
	if !isIface {
		return []string{key + "." + name}
	}
	var out []string
	for typ, set := range ts.methodSets {
		if set[name] && coversAll(set, iface) {
			out = append(out, typ+"."+name)
		}
	}
	sort.Strings(out)
	return out
}

// coversAll reports whether set holds every name in names.
func coversAll(set map[string]bool, names []string) bool {
	for _, n := range names {
		if !set[n] {
			return false
		}
	}
	return true
}

// fieldType returns the type key of field name on type key, or "".
func (ts *types) fieldType(key, name string) string {
	ref, ok := ts.fields[key][name]
	if !ok {
		return ""
	}
	return typeKey(ref.f, ref.expr)
}
