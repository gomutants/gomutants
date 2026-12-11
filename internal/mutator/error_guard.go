package mutator

import (
	"go/ast"
	"go/token"
	"strings"
)

type errorGuard struct{}

func (m *errorGuard) Type() MutationType { return ErrorGuard }

// Discover replaces `if ... err == nil` conditions with `true`, and
// `if ... err != nil` conditions with `false` when the `if` has an `else`
// branch or a call operand (e.g. `ctx.Err() != nil`), preserving any if-init
// statement. Bare `if err != nil { ... }` without an `else` branch and with a
// non-call operand is skipped because BRANCH_IF already emits an identical
// mutation.
func (m *errorGuard) Discover(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
	declared := declaredTypes(file)
	ctxPkg := contextImportName(file)
	ifConds := make(map[ast.Node]*ast.IfStmt)
	var out []MutantCandidate
	inspectScoped(file, ctxPkg, declared, func(n ast.Node, s *varScope) {
		if ifStmt, ok := n.(*ast.IfStmt); ok {
			ifConds[ifStmt.Cond] = ifStmt
			return
		}
		ifStmt, ok := ifConds[n]
		if !ok {
			return
		}
		if repl, ok := errorGuardReplacement(ifStmt.Cond, ifStmt.Else != nil, s); ok {
			out = append(out, spanCandidate(fset, src, ErrorGuard, ifStmt.Cond.Pos(), ifStmt.Cond.End(), repl))
		}
	})
	return out
}

func errorGuardReplacement(cond ast.Expr, hasElse bool, s *varScope) (string, bool) {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return "", false
	}
	operand := nonNilOperand(bin.X, bin.Y)
	if !isErrorExpr(operand, s) {
		return "", false
	}
	if bin.Op == token.EQL {
		return "true", true
	}
	if bin.Op == token.NEQ && (hasElse || isCallExpr(operand)) {
		return "false", true
	}
	return "", false
}

func isCallExpr(expr ast.Expr) bool {
	_, ok := ast.Unparen(expr).(*ast.CallExpr)
	return ok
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
		return ok && len(e.Args) == 0 && sel.Sel.Name == "Err"
	}
	return false
}

func isErrorName(name string) bool {
	return name == "err" || strings.HasSuffix(name, "Err")
}
