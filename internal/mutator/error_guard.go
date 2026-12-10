package mutator

import (
	"go/ast"
	"go/token"
	"strings"
)

type errorGuard struct{}

func (m *errorGuard) Type() MutationType { return ErrorGuard }

// Discover replaces `if ... err != nil` conditions with `false` and
// `if ... err == nil` conditions with `true`, preserving any if-init statement.
func (m *errorGuard) Discover(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
	declared := declaredTypes(file)
	ctxPkg := contextImportName(file)
	ifConds := make(map[ast.Node]bool)
	var out []MutantCandidate
	inspectScoped(file, ctxPkg, declared, func(n ast.Node, s *varScope) {
		if ifStmt, ok := n.(*ast.IfStmt); ok {
			ifConds[ifStmt.Cond] = true
			return
		}
		if !ifConds[n] {
			return
		}
		expr := n.(ast.Expr)
		if repl, ok := errorGuardReplacement(expr, s); ok {
			out = append(out, spanCandidate(fset, src, ErrorGuard, expr.Pos(), expr.End(), repl))
		}
	})
	return out
}

func errorGuardReplacement(cond ast.Expr, s *varScope) (string, bool) {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return "", false
	}
	var repl string
	switch bin.Op {
	case token.NEQ:
		repl = "false"
	case token.EQL:
		repl = "true"
	default:
		return "", false
	}
	if !isErrorExpr(nonNilOperand(bin.X, bin.Y), s) {
		return "", false
	}
	return repl, true
}

func nonNilOperand(x, y ast.Expr) ast.Expr {
	if isNilIdent(y) {
		return x
	}
	if isNilIdent(x) {
		return y
	}
	return nil
}

func isNilIdent(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "nil"
}

func isErrorExpr(expr ast.Expr, s *varScope) bool {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if kind := s.lookup(e.Name); kind != varUnknown {
			return kind == varError
		}
		return isErrorName(e.Name)
	case *ast.SelectorExpr:
		return isErrorName(e.Sel.Name)
	case *ast.CallExpr:
		sel, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Err"
	}
	return false
}

func isErrorName(name string) bool {
	return name == "err" || strings.HasSuffix(name, "Err")
}
