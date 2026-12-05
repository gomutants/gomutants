package mutator

import (
	"go/ast"
	"go/token"
)

type statementRemove struct{}

func (s *statementRemove) Type() MutationType { return StatementRemove }

func (s *statementRemove) Discover(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
	var candidates []MutantCandidate
	ast.Inspect(file, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			// Only plain assignment (=), not short declaration (:=).
			// Skip malformed AssignStmt with empty Rhs (parser error recovery)
			// and blank-LHS `_ = expr` (byte-identical patch).
			// The replacement keeps the RHS, so its calls still run and
			// nothing it uses goes unused.
			if stmt.Tok == token.ASSIGN && len(stmt.Rhs) > 0 && !isBlankLhs(stmt.Lhs) {
				rhs := srcText(fset, src, stmt.Rhs[0].Pos(), stmt.Rhs[len(stmt.Rhs)-1].End())
				candidates = append(candidates, spanCandidate(fset, src, StatementRemove, stmt.Pos(), stmt.End(), "_ = "+rhs))
			}

		case *ast.ExprStmt:
			candidates = append(candidates, spanCandidate(fset, src, StatementRemove, stmt.Pos(), stmt.End(), "_ = 0"))

		case *ast.IncDecStmt:
			// Replace "x++" / "x--" with "_ = x".
			xText := srcText(fset, src, stmt.X.Pos(), stmt.X.End())
			candidates = append(candidates, spanCandidate(fset, src, StatementRemove, stmt.Pos(), stmt.End(), "_ = "+xText))
		}
		return true
	})
	return candidates
}

func isBlankLhs(lhs []ast.Expr) bool {
	if len(lhs) != 1 {
		return false
	}
	id, ok := lhs[0].(*ast.Ident)
	return ok && id.Name == "_"
}
