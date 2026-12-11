package mutator

import (
	"go/ast"
	"go/token"
	"strconv"
)

// varKind classifies a variable binding tracked within a single file's lexical
// scopes. The zero value (varUnknown) represents both unbound names and
// bindings whose type cannot be inferred syntactically (e.g. `err := pkg.Do()`).
type varKind uint8

const (
	varUnknown varKind = iota
	varOther           // explicitly known to be neither context.Context nor error
	varContext         // context.Context
	varError           // predeclared error
)

type varScope struct {
	parent *varScope
	vars   map[string]varKind
}

func (s *varScope) set(name string, kind varKind) {
	if s.vars == nil {
		s.vars = make(map[string]varKind)
	}
	s.vars[name] = kind
}

func (s *varScope) lookup(name string) (kind varKind) {
	for cur := s; cur != nil; cur = cur.parent {
		if k, ok := cur.vars[name]; ok {
			return k
		}
	}
	return
}

type scopeFrame struct {
	scope *varScope
	node  ast.Node
}

// inspectScoped walks file in lexical scope order, calling visit with each
// node and the active variable scope. Parameter and result bindings take
// effect on function entry; ValueSpec and short-declaration (`:=`) bindings
// take effect on node exit so initializers resolve in the enclosing scope
// while subsequent statements (and if-conditions) see the new bindings.
func inspectScoped(file *ast.File, ctxPkg string, declared map[string]ast.Expr, visit func(ast.Node, *varScope)) {
	cur := &varScope{}
	seedPackageVars(cur, file, ctxPkg, declared)

	var stack []scopeFrame
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			cur = top.scope
			bindOnExit(cur, top.node, topNode(stack), ctxPkg, declared)
		} else {
			parent := topNode(stack)
			stack = append(stack, scopeFrame{scope: cur, node: n})
			if opensScope(n, parent) {
				cur = &varScope{parent: cur}
			}
			bindOnEnter(cur, n, ctxPkg, declared)
			visit(n, cur)
		}
		return true
	})
}

func topNode(stack []scopeFrame) ast.Node {
	if len(stack) == 0 {
		return nil
	}
	return stack[len(stack)-1].node
}

// seedPackageVars binds package-level var declarations up front because they
// are visible across the file in any order.
func seedPackageVars(cur *varScope, file *ast.File, ctxPkg string, declared map[string]ast.Expr) {
	for _, decl := range file.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			for _, spec := range gd.Specs {
				bindValueSpec(cur, spec.(*ast.ValueSpec), ctxPkg, declared)
			}
		}
	}
}

func bindOnEnter(s *varScope, n ast.Node, ctxPkg string, declared map[string]ast.Expr) {
	switch node := n.(type) {
	case *ast.FuncDecl:
		bindFields(s, node.Recv, ctxPkg, declared)
		bindFuncType(s, node.Type, ctxPkg, declared)
	case *ast.FuncLit:
		bindFuncType(s, node.Type, ctxPkg, declared)
	}
}

func bindOnExit(s *varScope, n, parent ast.Node, ctxPkg string, declared map[string]ast.Expr) {
	switch node := n.(type) {
	case *ast.ValueSpec:
		bindValueSpec(s, node, ctxPkg, declared)
	case *ast.AssignStmt:
		if node.Tok == token.DEFINE {
			bindShortDecl(s, node, ctxPkg)
		}
	}
	// RangeStmt.X evaluates in the enclosing scope; bind Key/Value only after X exits.
	if rng, ok := parent.(*ast.RangeStmt); ok && rng.Tok == token.DEFINE && n == rng.X {
		bindIdentExpr(s, rng.Key, varUnknown)
		bindIdentExpr(s, rng.Value, varUnknown)
	}
}

// opensScope reports whether n starts a new lexical block. A function's body
// *ast.BlockStmt shares the same block as its receiver/params/results so `:=`
// redeclarations in the body preserve parameter kinds.
func opensScope(n, parent ast.Node) bool {
	switch n.(type) {
	case *ast.FuncDecl, *ast.FuncLit,
		*ast.IfStmt, *ast.ForStmt, *ast.RangeStmt,
		*ast.SwitchStmt, *ast.TypeSwitchStmt,
		*ast.CaseClause, *ast.CommClause:
		return true
	case *ast.BlockStmt:
		return !isFuncNode(parent)
	}
	return false
}

func isFuncNode(n ast.Node) bool {
	switch n.(type) {
	case *ast.FuncDecl, *ast.FuncLit:
		return true
	}
	return false
}

func bindFuncType(s *varScope, ft *ast.FuncType, ctxPkg string, declared map[string]ast.Expr) {
	bindFields(s, ft.Params, ctxPkg, declared)
	bindFields(s, ft.Results, ctxPkg, declared)
}

func bindFields(s *varScope, fl *ast.FieldList, ctxPkg string, declared map[string]ast.Expr) {
	if fl == nil {
		return
	}
	for _, f := range fl.List {
		kind := classifyType(f.Type, ctxPkg, declared)
		for _, name := range f.Names {
			s.set(name.Name, kind)
		}
	}
}

func bindValueSpec(s *varScope, vs *ast.ValueSpec, ctxPkg string, declared map[string]ast.Expr) {
	if vs.Type != nil {
		kind := classifyType(vs.Type, ctxPkg, declared)
		for _, name := range vs.Names {
			s.set(name.Name, kind)
		}
		return
	}
	if isPairContextInit(len(vs.Names), vs.Values, ctxPkg) {
		s.set(vs.Names[0].Name, varContext)
		s.set(vs.Names[1].Name, varOther)
		return
	}
	for i, name := range vs.Names {
		kind := varUnknown
		if len(vs.Names) == len(vs.Values) {
			kind = classifyExpr(vs.Values[i], s, ctxPkg)
		}
		s.set(name.Name, kind)
	}
}

func bindShortDecl(s *varScope, stmt *ast.AssignStmt, ctxPkg string) {
	if isPairContextInit(len(stmt.Lhs), stmt.Rhs, ctxPkg) {
		bindIdentExpr(s, stmt.Lhs[0], varContext)
		bindIdentExpr(s, stmt.Lhs[1], varOther)
		return
	}
	for i, lhs := range stmt.Lhs {
		kind := varUnknown
		if len(stmt.Lhs) == len(stmt.Rhs) {
			kind = classifyExpr(stmt.Rhs[i], s, ctxPkg)
		}
		bindIdentExpr(s, lhs, kind)
	}
}

func isPairContextInit(lhsLen int, rhs []ast.Expr, ctxPkg string) bool {
	return lhsLen == 2 && len(rhs) == 1 && isContextCall(rhs[0], ctxPkg, pairContextCtors)
}

// bindIdentExpr binds expr in s unless s already holds a known kind for that
// name: in Go, redeclaring a variable in the same block with `:=` cannot change
// its type, so an existing known kind is preserved.
func bindIdentExpr(s *varScope, expr ast.Expr, kind varKind) {
	if id, ok := expr.(*ast.Ident); ok && s.vars[id.Name] == varUnknown {
		s.set(id.Name, kind)
	}
}

func classifyType(expr ast.Expr, ctxPkg string, declared map[string]ast.Expr) varKind {
	switch t := ast.Unparen(expr).(type) {
	case *ast.SelectorExpr:
		if t.X.(*ast.Ident).Name == ctxPkg && t.Sel.Name == "Context" {
			return varContext
		}
	case *ast.Ident:
		if _, shadowed := declared["error"]; t.Name == "error" && !shadowed {
			return varError
		}
	}
	return varOther
}

func classifyExpr(expr ast.Expr, s *varScope, ctxPkg string) (kind varKind) {
	if isContextCall(expr, ctxPkg, singleContextCtors) {
		return varContext
	}
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		return s.lookup(id.Name)
	}
	return
}

// contextImportName returns the local identifier bound to the standard
// "context" package in file, or "" when the file does not bind one.
func contextImportName(file *ast.File) string {
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != "context" {
			continue
		}
		if imp.Name == nil {
			return "context"
		}
		if imp.Name.Name != "_" && imp.Name.Name != "." {
			return imp.Name.Name
		}
	}
	return ""
}
