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
// call, or an immediately-invoked zero-arg closure whose sole statement is
// such a call. Turning `mu.Lock(); defer mu.Unlock()` into eager `mu.Unlock()`
// cannot be observed by non-racy unit tests, producing unactionable noise
// across idiomatic Go code.
func isMutexUnlock(call *ast.CallExpr) bool {
	if len(call.Args) != 0 {
		return false
	}
	switch fn := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		return fn.Sel.Name == "Unlock" || fn.Sel.Name == "RUnlock"
	case *ast.FuncLit:
		return isUnlockBody(fn.Body.List)
	}
	return false
}

func isUnlockBody(stmts []ast.Stmt) bool {
	if len(stmts) != 1 {
		return false
	}
	expr, ok := stmts[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	inner, ok := ast.Unparen(expr.X).(*ast.CallExpr)
	return ok && isMutexUnlock(inner)
}

// selectClauseRemove drops channel-case (wantDefault=false) or default
// (wantDefault=true) CommClauses from select statements with at least two
// clauses. Single-clause selects are skipped because removing the sole clause
// leaves `select {}`, an unconditional deadlock. Clauses holding the sole
// reference to an outer label are skipped to avoid guaranteed NOT VIABLE builds.
func selectClauseRemove(typ MutationType, wantDefault bool) Mutator {
	return &funcMutator{
		typ: typ,
		discover: func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
			var out []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				body := funcBody(n)
				if body == nil {
					return true
				}
				refs := labelRefCounts(body)
				inspectInFunc(body, func(m ast.Node) {
					out = appendSelectClauses(out, fset, src, typ, wantDefault, m, refs)
				})
				return true
			})
			return out
		},
	}
}

func appendSelectClauses(
	out []MutantCandidate,
	fset *token.FileSet,
	src []byte,
	typ MutationType,
	wantDefault bool,
	n ast.Node,
	funcRefs map[string]int,
) []MutantCandidate {
	sel, ok := n.(*ast.SelectStmt)
	if !ok || len(sel.Body.List) < 2 {
		return out
	}
	rbrace := fset.Position(sel.Body.Rbrace).Offset
	for _, stmt := range sel.Body.List {
		cc := stmt.(*ast.CommClause)
		if (cc.Comm == nil) != wantDefault || orphansLabel(cc, funcRefs) {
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
	return out
}

func funcBody(n ast.Node) *ast.BlockStmt {
	switch fn := n.(type) {
	case *ast.FuncDecl:
		return fn.Body
	case *ast.FuncLit:
		return fn.Body
	}
	return nil
}

// inspectInFunc walks root without descending into nested function literals
// (whose labels live in a separate scope).
func inspectInFunc(root ast.Node, visit func(ast.Node)) {
	ast.Inspect(root, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		visit(n)
		return true
	})
}

func labelRefCounts(body *ast.BlockStmt) map[string]int {
	refs := make(map[string]int)
	inspectInFunc(body, func(n ast.Node) {
		if b, ok := n.(*ast.BranchStmt); ok && b.Label != nil {
			refs[b.Label.Name]++
		}
	})
	return refs
}

// orphansLabel reports whether removing cc would leave a label declared
// outside cc with zero remaining references in the enclosing function.
func orphansLabel(cc *ast.CommClause, funcRefs map[string]int) bool {
	localDefs := make(map[string]bool)
	localRefs := make(map[string]int)
	inspectInFunc(cc, func(n ast.Node) {
		switch node := n.(type) {
		case *ast.LabeledStmt:
			localDefs[node.Label.Name] = true
		case *ast.BranchStmt:
			if node.Label != nil {
				localRefs[node.Label.Name]++
			}
		}
	})
	for name, count := range localRefs {
		if !localDefs[name] && count == funcRefs[name] {
			return true
		}
	}
	return false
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
