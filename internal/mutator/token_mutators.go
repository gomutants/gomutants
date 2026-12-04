package mutator

import (
	"go/ast"
	"go/token"
)

// funcMutator adapts a discovery function into a Mutator.
type funcMutator struct {
	typ      MutationType
	discover func(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate
}

func (m *funcMutator) Type() MutationType { return m.typ }

func (m *funcMutator) Discover(fset *token.FileSet, file *ast.File, src []byte) []MutantCandidate {
	return m.discover(fset, file, src)
}

// tokenCandidate builds a MutantCandidate replacing orig with repl at p.
func tokenCandidate(fset *token.FileSet, typ MutationType, p token.Pos, orig, repl string) MutantCandidate {
	pos := fset.Position(p)
	return MutantCandidate{
		Type:        typ,
		Pos:         Position{Filename: pos.Filename, Line: pos.Line, Column: pos.Column, Offset: pos.Offset},
		Original:    orig,
		Replacement: repl,
		StartOffset: pos.Offset,
		EndOffset:   pos.Offset + len(orig),
	}
}

// spanCandidate builds a MutantCandidate replacing the source span [start, end)
// with repl.
func spanCandidate(fset *token.FileSet, src []byte, typ MutationType, start, end token.Pos, repl string) MutantCandidate {
	pos := fset.Position(start)
	endOffset := fset.Position(end).Offset
	return MutantCandidate{
		Type:        typ,
		Pos:         Position{Filename: pos.Filename, Line: pos.Line, Column: pos.Column, Offset: pos.Offset},
		Original:    string(src[pos.Offset:endOffset]),
		Replacement: repl,
		StartOffset: pos.Offset,
		EndOffset:   endOffset,
	}
}

// srcText extracts the exact source substring covered by [start, end).
func srcText(fset *token.FileSet, src []byte, start, end token.Pos) string {
	return string(src[fset.Position(start).Offset:fset.Position(end).Offset])
}

// tokenSwap builds a Mutator that walks the AST, extracts a token position and
// kind from each node, and emits a candidate whenever swaps maps that token.
func tokenSwap(
	typ MutationType,
	extract func(ast.Node) (token.Pos, token.Token),
	swaps map[token.Token]token.Token,
) Mutator {
	return &funcMutator{
		typ: typ,
		discover: func(fset *token.FileSet, file *ast.File, _ []byte) []MutantCandidate {
			var candidates []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				pos, tok := extract(n)
				if tok != token.ILLEGAL {
					if replacement, ok := swaps[tok]; ok {
						candidates = append(candidates, tokenCandidate(fset, typ, pos, tok.String(), replacement.String()))
					}
				}
				return true
			})
			return candidates
		},
	}
}

func binaryOp(n ast.Node) (pos token.Pos, tok token.Token) {
	if bin, ok := n.(*ast.BinaryExpr); ok {
		return bin.OpPos, bin.Op
	}
	return
}

func assignOp(n ast.Node) (pos token.Pos, tok token.Token) {
	if stmt, ok := n.(*ast.AssignStmt); ok {
		return stmt.TokPos, stmt.Tok
	}
	return
}

func incDecOp(n ast.Node) (pos token.Pos, tok token.Token) {
	if inc, ok := n.(*ast.IncDecStmt); ok {
		return inc.TokPos, inc.Tok
	}
	return
}

// unlabelledBranchOp extracts unlabelled break/continue statements; labelled
// ones are skipped because `break L` -> `continue L` can fail to compile when
// L labels a non-continuable construct.
func unlabelledBranchOp(n ast.Node) (pos token.Pos, tok token.Token) {
	if stmt, ok := n.(*ast.BranchStmt); ok && stmt.Label == nil {
		return stmt.TokPos, stmt.Tok
	}
	return
}

// subOp extracts both unary and binary `-` operators (gremlins-compat).
func subOp(n ast.Node) (pos token.Pos, tok token.Token) {
	switch node := n.(type) {
	case *ast.UnaryExpr:
		return node.OpPos, node.Op
	case *ast.BinaryExpr:
		return node.OpPos, node.Op
	}
	return
}

// arithmeticSwaps maps each arithmetic operator to a single replacement.
// Asymmetric by design: REM -> MUL catches divisor/remainder confusion,
// while MUL -> REM fails to compile on float operands (NotViable).
var arithmeticSwaps = map[token.Token]token.Token{
	token.ADD: token.SUB,
	token.SUB: token.ADD,
	token.MUL: token.QUO,
	token.QUO: token.MUL,
	token.REM: token.MUL,
}

var boundarySwaps = map[token.Token]token.Token{
	token.LSS: token.LEQ,
	token.LEQ: token.LSS,
	token.GTR: token.GEQ,
	token.GEQ: token.GTR,
}

var negationSwaps = map[token.Token]token.Token{
	token.EQL: token.NEQ,
	token.NEQ: token.EQL,
	token.LSS: token.GEQ,
	token.GEQ: token.LSS,
	token.GTR: token.LEQ,
	token.LEQ: token.GTR,
}

var invertLogicalSwaps = map[token.Token]token.Token{
	token.LAND: token.LOR,
	token.LOR:  token.LAND,
}

var incDecSwaps = map[token.Token]token.Token{
	token.INC: token.DEC,
	token.DEC: token.INC,
}

var invertNegativeSwaps = map[token.Token]token.Token{
	token.SUB: token.ADD,
}

var invertAssignmentsSwaps = map[token.Token]token.Token{
	token.ADD_ASSIGN: token.SUB_ASSIGN,
	token.SUB_ASSIGN: token.ADD_ASSIGN,
	token.MUL_ASSIGN: token.QUO_ASSIGN,
	token.QUO_ASSIGN: token.MUL_ASSIGN,
	token.REM_ASSIGN: token.MUL_ASSIGN,
}

// invertBitwiseSwaps covers the bitwise binary operators. XOR and AND_NOT
// fall back to AND because XOR <-> OR / AND_NOT <-> OR don't carry the same
// semantic flip, while -> AND most reliably surfaces a wrong result.
var invertBitwiseSwaps = map[token.Token]token.Token{
	token.AND:     token.OR,
	token.OR:      token.AND,
	token.XOR:     token.AND,
	token.AND_NOT: token.AND,
	token.SHL:     token.SHR,
	token.SHR:     token.SHL,
}

var invertBitwiseAssignSwaps = map[token.Token]token.Token{
	token.AND_ASSIGN:     token.OR_ASSIGN,
	token.OR_ASSIGN:      token.AND_ASSIGN,
	token.XOR_ASSIGN:     token.AND_ASSIGN,
	token.AND_NOT_ASSIGN: token.AND_ASSIGN,
	token.SHL_ASSIGN:     token.SHR_ASSIGN,
	token.SHR_ASSIGN:     token.SHL_ASSIGN,
}

var invertLoopCtrlSwaps = map[token.Token]token.Token{
	token.BREAK:    token.CONTINUE,
	token.CONTINUE: token.BREAK,
}

// removeSelfAssignSwaps drops the operator from every compound assignment
// (`x op= y` -> `x = y`), discarding the previous value of x.
var removeSelfAssignSwaps = map[token.Token]token.Token{
	token.ADD_ASSIGN:     token.ASSIGN,
	token.SUB_ASSIGN:     token.ASSIGN,
	token.MUL_ASSIGN:     token.ASSIGN,
	token.QUO_ASSIGN:     token.ASSIGN,
	token.REM_ASSIGN:     token.ASSIGN,
	token.AND_ASSIGN:     token.ASSIGN,
	token.OR_ASSIGN:      token.ASSIGN,
	token.XOR_ASSIGN:     token.ASSIGN,
	token.AND_NOT_ASSIGN: token.ASSIGN,
	token.SHL_ASSIGN:     token.ASSIGN,
	token.SHR_ASSIGN:     token.ASSIGN,
}

// newRemoveLogicalNot drops `!` from logical-negation expressions (`!ok` -> `ok`),
// skipping negated comparisons (`!(a == b)`) that CONDITIONALS_NEGATION already
// covers to avoid duplicate mutants with identical behavior.
func newRemoveLogicalNot() Mutator {
	return &funcMutator{
		typ: RemoveLogicalNot,
		discover: func(fset *token.FileSet, file *ast.File, _ []byte) []MutantCandidate {
			var candidates []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				unary, ok := n.(*ast.UnaryExpr)
				if ok && unary.Op == token.NOT && !negatesComparison(unary.X) {
					candidates = append(candidates, tokenCandidate(fset, RemoveLogicalNot, unary.OpPos, "!", ""))
				}
				return true
			})
			return candidates
		},
	}
}

func negatesComparison(e ast.Expr) bool {
	bin, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	_, ok = negationSwaps[bin.Op]
	return ok
}

// newInvertBitwise swaps bitwise binary operators while skipping union `|`
// operators inside generic type constraints (which parse as *ast.BinaryExpr
// with token.OR but are type syntax rather than runtime logic).
func newInvertBitwise() Mutator {
	return &funcMutator{
		typ: InvertBitwise,
		discover: func(fset *token.FileSet, file *ast.File, _ []byte) []MutantCandidate {
			constraintOps := constraintBinaryOps(file)
			var candidates []MutantCandidate
			ast.Inspect(file, func(n ast.Node) bool {
				bin, ok := n.(*ast.BinaryExpr)
				if ok && !constraintOps[bin.OpPos] {
					if replacement, ok := invertBitwiseSwaps[bin.Op]; ok {
						candidates = append(candidates, tokenCandidate(fset, InvertBitwise, bin.OpPos, bin.Op.String(), replacement.String()))
					}
				}
				return true
			})
			return candidates
		},
	}
}

// constraintBinaryOps returns the set of OpPos for every binary operator in a
// generic type-constraint position (interface type elements and type-parameter
// lists on generic types and functions).
func constraintBinaryOps(file *ast.File) map[token.Pos]bool {
	ops := make(map[token.Pos]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.InterfaceType:
			recordInterfaceOps(t, ops)
		case *ast.TypeSpec:
			recordTypeParamOps(t.TypeParams, ops)
		case *ast.FuncType:
			recordTypeParamOps(t.TypeParams, ops)
		}
		return true
	})
	return ops
}

func recordBinaryOps(expr ast.Expr, ops map[token.Pos]bool) {
	ast.Inspect(expr, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok {
			ops[b.OpPos] = true
		}
		return true
	})
}

func recordInterfaceOps(it *ast.InterfaceType, ops map[token.Pos]bool) {
	for _, f := range it.Methods.List {
		// Empty Names => embedded type element (constraint), not a method.
		if len(f.Names) == 0 {
			recordBinaryOps(f.Type, ops)
		}
	}
}

func recordTypeParamOps(tp *ast.FieldList, ops map[token.Pos]bool) {
	if tp == nil {
		return
	}
	for _, f := range tp.List {
		recordBinaryOps(f.Type, ops)
	}
}
