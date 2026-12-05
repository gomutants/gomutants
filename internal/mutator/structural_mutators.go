package mutator

import (
	"go/ast"
	"go/token"
)

// emptyBlockMutator replaces non-empty blocks selected by extract with
// `{ _ = 0 }`.
func emptyBlockMutator(typ MutationType, extract func(ast.Node) *ast.BlockStmt) Mutator {
	return &funcMutator{
		typ: typ,
		discover: func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
			var candidates []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				if block := extract(n); block != nil && len(block.List) > 0 {
					candidates = append(candidates, spanCandidate(fset, src, typ, block.Lbrace, block.End(), "{ _ = 0 }"))
				}
				return true
			})
			return candidates
		},
	}
}

func ifBody(n ast.Node) *ast.BlockStmt {
	if ifStmt, ok := n.(*ast.IfStmt); ok {
		return ifStmt.Body
	}
	return nil
}

// elseBlock extracts plain `else { ... }` blocks, skipping `else if` chains
// (whose Else is *ast.IfStmt) and nil Else.
func elseBlock(n ast.Node) *ast.BlockStmt {
	if ifStmt, ok := n.(*ast.IfStmt); ok {
		block, _ := ifStmt.Else.(*ast.BlockStmt)
		return block
	}
	return nil
}

func newBranchCase() Mutator {
	return &funcMutator{
		typ: BranchCase,
		discover: func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
			var candidates []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				if cc, ok := n.(*ast.CaseClause); ok {
					if body := trimTrailingEmpty(cc.Body); len(body) > 0 {
						candidates = append(candidates, spanCandidate(fset, src, BranchCase, body[0].Pos(), body[len(body)-1].End(), "_ = 0"))
					}
				}
				return true
			})
			return candidates
		},
	}
}

// trimTrailingEmpty drops explicit empty statements at the end of stmts. In
// unformatted source such a `;` can be the only separator before the next
// clause — `case 0:;default:` — so a body span reaching it would swallow
// the separator and leave `_ = 0default:`. Written as recursion rather than a
// loop because a loop's exit condition can be mutated into non-termination.
func trimTrailingEmpty(stmts []ast.Stmt) []ast.Stmt {
	if n := len(stmts); n > 0 {
		if _, ok := stmts[n-1].(*ast.EmptyStmt); ok {
			return trimTrailingEmpty(stmts[:n-1])
		}
	}
	return stmts
}

var logicalIdentity = map[token.Token]string{
	token.LAND: "true",
	token.LOR:  "false",
}

func newExpressionRemove() Mutator {
	return &funcMutator{
		typ: ExpressionRemove,
		discover: func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
			var candidates []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				if bin, ok := n.(*ast.BinaryExpr); ok {
					if identity, ok := logicalIdentity[bin.Op]; ok {
						for _, operand := range [2]ast.Expr{bin.X, bin.Y} {
							candidates = append(candidates, spanCandidate(fset, src, ExpressionRemove, operand.Pos(), operand.End(), identity))
						}
					}
				}
				return true
			})
			return candidates
		},
	}
}

// newLoopCondition replaces every `for ...; cond; ... { }` condition with
// `false`, skipping infinite loops, range loops, and conditions already
// written as `false`.
func newLoopCondition() Mutator {
	return &funcMutator{
		typ: LoopCondition,
		discover: func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
			var out []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				if forStmt, ok := n.(*ast.ForStmt); ok && forStmt.Cond != nil {
					cand := spanCandidate(fset, src, LoopCondition, forStmt.Cond.Pos(), forStmt.Cond.End(), "false")
					if cand.Original != "false" {
						out = append(out, cand)
					}
				}
				return true
			})
			return out
		},
	}
}

// newRangeBreak inserts an unconditional `break` immediately after the opening
// brace of every `for ... range` body that does not already begin with an
// unlabelled `break`.
func newRangeBreak() Mutator {
	return &funcMutator{
		typ: RangeBreak,
		discover: func(fset *token.FileSet, file *ast.File, _ []byte) []MutantCandidate {
			var out []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				if rng, ok := n.(*ast.RangeStmt); ok && !startsWithUnlabelledBreak(rng.Body.List) {
					pos := fset.Position(rng.Body.Lbrace)
					insertOffset := pos.Offset + 1
					out = append(out, MutantCandidate{
						Type:        RangeBreak,
						Pos:         Position{Filename: pos.Filename, Line: pos.Line, Column: pos.Column, Offset: insertOffset},
						Original:    "",
						Replacement: " break;",
						StartOffset: insertOffset,
						EndOffset:   insertOffset,
					})
				}
				return true
			})
			return out
		},
	}
}

func startsWithUnlabelledBreak(stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	b, ok := stmts[0].(*ast.BranchStmt)
	return ok && b.Tok == token.BREAK && b.Label == nil
}
