package mutator

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"math"
	"strconv"
	"strings"
)

// literalStep is the single Mutator implementation behind the four
// numeric-literal stepping mutators (INTEGER_INCREMENT / INTEGER_DECREMENT /
// FLOAT_INCREMENT / FLOAT_DECREMENT). Each registered instance carries the
// (MutationType, target literal kind, ±1 delta) tuple it stamps onto its
// candidates.
//
// Behaviour notes:
//   - For token.INT, signed-overflow on the increment side is detected by
//     sign-flip after wrap; such literals are skipped (no usable mutation).
//     The mirror case (decrementing past MinInt64) is unreachable because
//     every BasicLit reaching here has v >= 0 — Go's parser models `-N` as
//     unary minus around the positive literal `N`.
//   - For token.FLOAT, the result is re-formatted in `'g'` form and ".0" is
//     appended when the formatted string would otherwise parse as an int
//     literal (e.g. `1.0+1.0 -> 2 -> 2.0`); this keeps the file parseable.
//   - No "skip when replacement == source" guard exists or is needed: with
//     delta != 0 and re-formatting that normalises representation, the
//     canonical output can never collide byte-for-byte with the source span.
type literalStep struct {
	typ   MutationType
	kind  token.Token
	delta int
}

func (m *literalStep) Type() MutationType { return m.typ }

func (m *literalStep) Discover(fset *token.FileSet, file *ast.File, _ []byte) []MutantCandidate {
	var out []MutantCandidate
	ast.Inspect(file, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == m.kind {
			if replacement, ok := mutateNumericLiteral(lit.Value, m.kind, m.delta); ok {
				out = append(out, tokenCandidate(fset, m.typ, lit.ValuePos, lit.Value, replacement))
			}
		}
		return true
	})
	return out
}

// mutateNumericLiteral parses src (an integer or float literal as written in
// source, with optional underscore separators) and returns the canonical
// decimal text of src+delta. Returns ok=false when the literal can't be
// parsed as a 64-bit value or applying delta would overflow.
func mutateNumericLiteral(src string, kind token.Token, delta int) (string, bool) {
	switch kind {
	case token.INT:
		v, err := strconv.ParseInt(src, 0, 64)
		if err != nil {
			// Untyped int constants in Go can exceed int64 (e.g. 1<<63);
			// skip them rather than guess a representation. ParseInt
			// returns (MaxInt64, ErrRange) for too-large positives — the
			// IntegerIncrement path would then wrap to MinInt64 and be
			// caught by the overflow guard below (equivalence), but the
			// IntegerDecrement path would silently emit a bogus
			// "MaxInt64-1" replacement without this early return. The
			// BRANCH_IF mutant on this block is therefore killable, and
			// is killed by TestIntegerDecrementSkipsUnparseable.
			return "", false
		}
		// Signed overflow wraps in Go; detect MaxInt64 when stepping up.
		// Decrementing past MinInt64 is unreachable here because Go's parser
		// models `-N` as a unary minus around the positive literal `N`.
		if delta == 1 && v == math.MaxInt64 {
			return "", false
		}
		return strconv.FormatInt(v+int64(delta), 10), true
	case token.FLOAT:
		f, _ := constant.Float64Val(constant.MakeFromLiteral(src, token.FLOAT, 0))
		if f > math.MaxFloat64 {
			return "", false
		}
		result := f + float64(delta)
		s := fmt.Sprintf("%g", result)
		// %g may emit `"1"` for 1.0; force it to remain a float
		// literal so the surrounding code still type-checks.
		if !strings.ContainsAny(s, ".eEpP") {
			s += ".0"
		}
		return s, true
	}
	return "", false
}
