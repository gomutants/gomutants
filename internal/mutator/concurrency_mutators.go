package mutator

import (
	"go/ast"
	"go/scanner"
	"go/token"
)

// dropKeyword builds a Mutator that deletes a leading statement keyword
// extracted by extract (used for GOROUTINE_REMOVE and DEFER_REMOVE).
func dropKeyword(typ MutationType, extract func(ast.Node) (token.Pos, string)) Mutator {
	return &funcMutator{
		typ: typ,
		discover: func(fset *token.FileSet, file *ast.File, _ []byte) []MutantCandidate {
			var out []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				if pos, kw := extract(n); kw != "" {
					out = append(out, tokenCandidate(fset, typ, pos, kw, ""))
				}
				return true
			})
			return out
		},
	}
}

func goKeyword(n ast.Node) (pos token.Pos, kw string) {
	if s, ok := n.(*ast.GoStmt); ok {
		return s.Go, "go"
	}
	return
}

func deferKeyword(n ast.Node) (pos token.Pos, kw string) {
	if s, ok := n.(*ast.DeferStmt); ok && !isMutexUnlock(s.Call) {
		return s.Defer, "defer"
	}
	return
}

// isMutexUnlock reports whether call is a zero-arg .Unlock() or .RUnlock()
// call. Turning `mu.Lock(); defer mu.Unlock()` into eager `mu.Unlock()`
// cannot be observed by non-racy unit tests, producing unactionable noise
// across idiomatic Go code.
func isMutexUnlock(call *ast.CallExpr) bool {
	if len(call.Args) != 0 {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Unlock" || sel.Sel.Name == "RUnlock")
}

// selectClauseRemove drops channel-case (wantDefault=false) or default
// (wantDefault=true) CommClauses from select statements with at least two
// clauses. Single-clause selects are skipped because removing the sole clause
// leaves `select {}`, an unconditional deadlock.
func selectClauseRemove(typ MutationType, wantDefault bool) Mutator {
	return &funcMutator{
		typ: typ,
		discover: func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
			var out []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectStmt)
				if !ok || len(sel.Body.List) < 2 {
					return true
				}
				rbrace := fset.Position(sel.Body.Rbrace).Offset
				for _, stmt := range sel.Body.List {
					cc := stmt.(*ast.CommClause)
					if (cc.Comm == nil) != wantDefault {
						continue
					}
					start := fset.Position(cc.Pos())
					end := clauseEnd(src, fset.Position(cc.End()).Offset, rbrace)
					pos := fset.Position(clauseReportPos(sel, cc))
					out = append(out, MutantCandidate{
						Type:        typ,
						Pos:         Position{Filename: pos.Filename, Line: pos.Line, Column: pos.Column, Offset: pos.Offset},
						Original:    string(src[start.Offset:end]),
						Replacement: "",
						StartOffset: start.Offset,
						EndOffset:   end,
					})
				}
				return true
			})
			return out
		},
	}
}

// clauseReportPos returns a position inside a Go coverage block for cc:
// the first non-empty body statement when present (matching cmd/cover's
// per-clause block), or the enclosing `select` keyword for empty clauses
// (which have no clause body block of their own). Reporting on cc.Pos()
// instead would sit outside every coverage block, misclassifying uncovered
// clauses as covered and bypassing per-test routing.
func clauseReportPos(sel *ast.SelectStmt, cc *ast.CommClause) token.Pos {
	for _, s := range cc.Body {
		if _, empty := s.(*ast.EmptyStmt); !empty {
			return s.Pos()
		}
	}
	return sel.Select
}

// clauseEnd returns end advanced past an explicit `;` terminating a select
// clause (e.g. `case <-a: f(); default:` or `case <-a: f() /*c*/; default:`),
// so deleting the clause never leaves a stray `;` in the select body.
func clauseEnd(src []byte, end, limit int) int {
	tail := src[end:limit]
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(tail))
	var s scanner.Scanner
	s.Init(file, tail, nil, 0)
	pos, _, lit := s.Scan()
	if lit == ";" {
		return end + file.Offset(pos) + 1
	}
	return end
}
