package mutator

import (
	"go/ast"
	"go/token"
)

var singleContextCtors = map[string]bool{
	"Background":    true,
	"TODO":          true,
	"WithValue":     true,
	"WithoutCancel": true,
}

var pairContextCtors = map[string]bool{
	"WithCancel":        true,
	"WithCancelCause":   true,
	"WithDeadline":      true,
	"WithDeadlineCause": true,
	"WithTimeout":       true,
	"WithTimeoutCause":  true,
}

// nilPanickingContextCalls lists stdlib context functions whose first argument
// unconditionally panics when nil (inflating efficacy without testing behavior).
var nilPanickingContextCalls = map[string]bool{
	"AfterFunc":         true,
	"Cause":             true,
	"WithCancel":        true,
	"WithCancelCause":   true,
	"WithDeadline":      true,
	"WithDeadlineCause": true,
	"WithTimeout":       true,
	"WithTimeoutCause":  true,
	"WithValue":         true,
	"WithoutCancel":     true,
}

type contextNil struct{}

func (m *contextNil) Type() MutationType { return ContextNil }

// Discover replaces context.Context call arguments (scoped variables or direct
// context constructor calls) with nil, skipping the first argument of stdlib
// context functions that unconditionally panic on a nil parent.
func (m *contextNil) Discover(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
	var out []MutantCandidate
	if ctxPkg := contextImportName(file); ctxPkg != "" {
		inspectScoped(file, ctxPkg, nil, func(n ast.Node, s *varScope) {
			out = appendContextNilCandidates(out, fset, src, n, s, ctxPkg)
		})
	}
	return out
}

func appendContextNilCandidates(
	out []MutantCandidate,
	fset *token.FileSet,
	src []byte,
	n ast.Node,
	s *varScope,
	ctxPkg string,
) []MutantCandidate {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return out
	}
	skipFirst := isContextCall(call, ctxPkg, nilPanickingContextCalls)
	for i, arg := range call.Args {
		if i == 0 && skipFirst {
			continue
		}
		if isContextExpr(arg, s, ctxPkg) {
			out = append(out, spanCandidate(fset, src, ContextNil, arg.Pos(), arg.End(), "nil"))
		}
	}
	return out
}

func isContextExpr(expr ast.Expr, s *varScope, ctxPkg string) bool {
	if isContextCall(expr, ctxPkg, singleContextCtors) {
		return true
	}
	id, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && s.lookup(id.Name) == varContext
}

func isContextCall(expr ast.Expr, ctxPkg string, ctors map[string]bool) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == ctxPkg && ctors[sel.Sel.Name]
}
