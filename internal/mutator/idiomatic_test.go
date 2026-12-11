package mutator_test

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/patch"
)

func applyAllAndParse(t *testing.T, typ mutator.MutationType, src string) []string {
	t.Helper()
	fset, file, srcBytes := parse(t, src)
	m := findMutator(t, typ)
	cs := m.Discover(fset, file, srcBytes)
	out := make([]string, len(cs))
	for i, c := range cs {
		mutated, err := patch.ApplyMutant("test.go", srcBytes, c.StartOffset, c.EndOffset, c.Replacement)
		if err != nil {
			t.Fatalf("%s candidate %d ApplyMutant: %v", typ, i, err)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "test.go", mutated, 0); err != nil {
			t.Fatalf("%s candidate %d does not parse: %v\n%s", typ, i, err, mutated)
		}
		out[i] = string(mutated)
	}
	return out
}

func TestGoroutineRemove(t *testing.T) {
	src := `package p

func f(fn func()) {
	go fn()
	go func() { fn() }()
	fn()
}
`
	cs := assertReplacements(t, mutator.GoroutineRemove, src, []replacementCase{
		{"go", ""},
		{"go", ""},
	})
	if cs[0].Pos.Line != 4 || cs[1].Pos.Line != 5 {
		t.Errorf("unexpected lines: %d, %d", cs[0].Pos.Line, cs[1].Pos.Line)
	}
	patched := applyAllAndParse(t, mutator.GoroutineRemove, src)
	if !strings.Contains(patched[0], "\t fn()\n") {
		t.Errorf("patched[0] = %q, want call without go", patched[0])
	}
	if !strings.Contains(patched[1], "\t func() { fn() }()\n") {
		t.Errorf("patched[1] = %q, want func lit call without go", patched[1])
	}
}

func TestDeferRemove(t *testing.T) {
	src := `package p

type lock struct{}
func (*lock) Unlock()  {}
func (*lock) RUnlock() {}
func (*lock) Close()   {}

type keyedLock struct{}
func (*keyedLock) Unlock(int) {}

func f(mu *lock, km *keyedLock, ch chan int, fn func()) {
	defer fn()
	defer func() { fn() }()
	defer mu.Unlock()
	defer mu.RUnlock()
	defer func() { mu.Unlock() }()
	defer func() { mu.RUnlock() }()
	defer func() {}()
	defer func() { fn(); mu.Unlock() }()
	defer func() { _ = mu }()
	defer func() { <-ch }()
	defer mu.Close()
	defer km.Unlock(1)
	defer Unlock()
	fn()
}

func Unlock() {}
`
	cs := assertReplacements(t, mutator.DeferRemove, src, []replacementCase{
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
		{"defer", ""},
	})
	wantLines := []int{12, 13, 18, 19, 20, 21, 22, 23, 24}
	for i, want := range wantLines {
		if cs[i].Pos.Line != want {
			t.Errorf("cs[%d].Pos.Line = %d, want %d", i, cs[i].Pos.Line, want)
		}
	}
	patched := applyAllAndParse(t, mutator.DeferRemove, src)
	if !strings.Contains(patched[0], "\t fn()\n") {
		t.Errorf("patched[0] = %q, want call without defer", patched[0])
	}
}

func TestSelectCaseAndDefaultRemove(t *testing.T) {
	src := `package p

func f(a, b chan int) int {
	select {
	case v := <-a:
		return v
	case b <- 1:
		return 1
	default:
		return 0
	}
}
`
	caseCs := assertReplacements(t, mutator.SelectCaseRemove, src, []replacementCase{
		{"case v := <-a:\n\t\treturn v", ""},
		{"case b <- 1:\n\t\treturn 1", ""},
	})
	if caseCs[0].Pos.Line != 6 || caseCs[1].Pos.Line != 8 {
		t.Errorf("SELECT_CASE_REMOVE lines = %d, %d; want 6, 8", caseCs[0].Pos.Line, caseCs[1].Pos.Line)
	}
	defCs := assertReplacements(t, mutator.SelectDefaultRemove, src, []replacementCase{
		{"default:\n\t\treturn 0", ""},
	})
	if defCs[0].Pos.Line != 10 {
		t.Errorf("SELECT_DEFAULT_REMOVE line = %d, want 10", defCs[0].Pos.Line)
	}
	applyAllAndParse(t, mutator.SelectCaseRemove, src)
	applyAllAndParse(t, mutator.SelectDefaultRemove, src)
}

func TestSelectSkipsZeroAndOneClause(t *testing.T) {
	src := `package p

func f(a chan int) {
	select {}
	select {
	case <-a:
	}
	select {
	default:
	}
}
`
	requireCandidates(t, mutator.SelectCaseRemove, src, 0)
	requireCandidates(t, mutator.SelectDefaultRemove, src, 0)
}

func TestSelectExactTwoClauses(t *testing.T) {
	src := `package p

func f(a chan int) {
	select {
	case <-a:
	default:
	}
}
`
	caseCs := assertReplacements(t, mutator.SelectCaseRemove, src, []replacementCase{{"case <-a:", ""}})
	defCs := assertReplacements(t, mutator.SelectDefaultRemove, src, []replacementCase{{"default:", ""}})
	// Empty clauses get a zero-width cmd/cover block at Colon+1.
	if caseCs[0].Pos.Line != 5 || caseCs[0].Pos.Column != 11 {
		t.Errorf("empty case pos = %d:%d, want 5:11", caseCs[0].Pos.Line, caseCs[0].Pos.Column)
	}
	if defCs[0].Pos.Line != 6 || defCs[0].Pos.Column != 10 {
		t.Errorf("empty default pos = %d:%d, want 6:10", defCs[0].Pos.Line, defCs[0].Pos.Column)
	}
	applyAllAndParse(t, mutator.SelectCaseRemove, src)
	applyAllAndParse(t, mutator.SelectDefaultRemove, src)
}

func TestSelectExplicitSemicolonUsesFirstBodyStmt(t *testing.T) {
	src := `package p

func f(a chan int, g func()) {
	select {
	case <-a:
		;
		g()
	default:
		;
	}
}
`
	caseCs := assertReplacements(t, mutator.SelectCaseRemove, src, []replacementCase{
		{"case <-a:\n\t\t;\n\t\tg()", ""},
	})
	if caseCs[0].Pos.Line != 6 || caseCs[0].Pos.Column != 3 {
		t.Errorf("SELECT_CASE_REMOVE pos = %d:%d, want 6:3 (first body stmt semicolon)", caseCs[0].Pos.Line, caseCs[0].Pos.Column)
	}
	defCs := assertReplacements(t, mutator.SelectDefaultRemove, src, []replacementCase{
		{"default:\n\t\t;", ""},
	})
	if defCs[0].Pos.Line != 9 || defCs[0].Pos.Column != 3 {
		t.Errorf("SELECT_DEFAULT_REMOVE pos = %d:%d, want 9:3 (explicit semicolon stmt)", defCs[0].Pos.Line, defCs[0].Pos.Column)
	}
	applyAllAndParse(t, mutator.SelectCaseRemove, src)
	applyAllAndParse(t, mutator.SelectDefaultRemove, src)
}

func TestSelectUnformattedSemicolonsAndComments(t *testing.T) {
	src := `package p

func g() {}
func f(a, b chan int) {
	select{case<-a:g();case<-b:g() /*c*/ ;default:g();}
}
`
	assertReplacements(t, mutator.SelectCaseRemove, src, []replacementCase{
		{"case<-a:g();", ""},
		{"case<-b:g() /*c*/ ;", ""},
	})
	assertReplacements(t, mutator.SelectDefaultRemove, src, []replacementCase{
		{"default:g();", ""},
	})
	applyAllAndParse(t, mutator.SelectCaseRemove, src)
	applyAllAndParse(t, mutator.SelectDefaultRemove, src)
}

func TestContextNil(t *testing.T) {
	src := `package p

import "context"

var pkgCtx context.Context
var pkgBg = context.Background()
var pkgOther = 1

type svc struct{}

func (s *svc) handle(ctx context.Context, n int, work func(context.Context)) (resCtx context.Context) {
	work(ctx)
	work((ctx))
	work(pkgCtx)
	work(pkgBg)
	work(context.Background())
	work(context.TODO())
	work(context.WithValue(ctx, "k", "v"))
	work(context.WithoutCancel(ctx))

	sub, cancel := context.WithCancel(ctx)
	defer cancel()
	work(sub)

	sub2, cancel2 := context.WithTimeout(sub, 1)
	defer cancel2()
	work(sub2)

	var explicit context.Context = ctx
	work(explicit)

	copied := ctx
	work(copied)

	fn := func(inner context.Context) {
		work(inner)
	}
	fn(ctx)

	// Direct nil-panicking stdlib context calls skip arg 0 (parent),
	// while non-first context arguments (e.g. WithValue value) still mutate.
	_ = context.WithValue(ctx, "k", sub)
	_ = context.AfterFunc(ctx, func() {})
	_ = context.Cause(ctx)

	// Already nil or non-context arguments must be skipped.
	work(nil)
	_ = pkgOther
	_ = n
	return resCtx
}
`
	want := []replacementCase{
		{"ctx", "nil"},
		{"(ctx)", "nil"},
		{"pkgCtx", "nil"},
		{"pkgBg", "nil"},
		{"context.Background()", "nil"},
		{"context.TODO()", "nil"},
		{"context.WithValue(ctx, \"k\", \"v\")", "nil"},
		{"context.WithoutCancel(ctx)", "nil"},
		{"sub", "nil"},
		{"sub2", "nil"},
		{"explicit", "nil"},
		{"copied", "nil"},
		{"inner", "nil"},
		{"ctx", "nil"},
		{"sub", "nil"}, // arg 2 of context.WithValue(ctx, "k", sub)
	}
	assertReplacements(t, mutator.ContextNil, src, want)
	applyAllAndParse(t, mutator.ContextNil, src)
}

func TestContextNilImportVariantsAndShadowing(t *testing.T) {
	// No context import -> zero candidates even with identically named selector.
	noImport := `package p
type fake struct{}
func (fake) Background() any { return nil }
func f(x any) { var c fake; f(c.Background()) }
`
	requireCandidates(t, mutator.ContextNil, noImport, 0)

	// Blank and dot imports do not bind a selector identifier.
	blankImport := `package p
import _ "context"
func f(x any) { f(x) }
`
	requireCandidates(t, mutator.ContextNil, blankImport, 0)

	dotImport := `package p
import . "context"
func f(x Context) { _ = x }
`
	requireCandidates(t, mutator.ContextNil, dotImport, 0)

	// Blank or dot import followed by an aliased import still binds the alias.
	blankThenAlias := `package p
import _ "context"
import stdctx "context"
func f(ctx stdctx.Context, use func(stdctx.Context)) { use(ctx) }
`
	assertReplacements(t, mutator.ContextNil, blankThenAlias, []replacementCase{{"ctx", "nil"}})

	dotThenAlias := `package p
import . "context"
import stdctx "context"
func f(ctx stdctx.Context, use func(stdctx.Context)) { use(ctx) }
`
	assertReplacements(t, mutator.ContextNil, dotThenAlias, []replacementCase{{"ctx", "nil"}})

	// Aliased import + package var declared after function + lexical shadowing.
	aliased := `package p

import (
	"fmt"
	stdctx "context"
)

func f(ctx stdctx.Context, use func(any)) {
	use(lateCtx)
	use(stdctx.Background())
	// Shadow ctx with an integer in an inner block; RHS still sees outer ctx.
	if true {
		ctx := fmt.Sprint(ctx)
		use(ctx)
	}
	// Outer ctx is restored after inner block exits.
	use(ctx)
	// Shadow via for-range.
	for _, ctx := range []int{1} {
		use(ctx)
	}
	// Shadow via multi-return short decl.
	if ctx, ok := multi(); ok {
		use(ctx)
	}
	// Shadow via explicit non-context var in a bare block; outer ctx survives after.
	{
		var ctx int
		use(ctx)
	}
	use(ctx)
	// Shadow via untyped var without initializer (or multi-name var).
	{
		var ctx = 42
		use(ctx)
	}
	// Non-context selector call (wrong pkg or wrong method name).
	use(fmt.Sprint(1))
	// Non-ident receiver in call expression (func returning struct).
	use(getMaker().Background())
}

var lateCtx stdctx.Context

func multi() (int, bool) { return 0, true }
type maker struct{}
func (maker) Background() int { return 0 }
func getMaker() maker { return maker{} }
`
	assertReplacements(t, mutator.ContextNil, aliased, []replacementCase{
		{"lateCtx", "nil"},
		{"stdctx.Background()", "nil"},
		{"ctx", "nil"}, // RHS of `ctx := fmt.Sprint(ctx)` sees outer ctx!
		{"ctx", "nil"}, // after inner if-block exits
		{"ctx", "nil"}, // after bare `{ var ctx int }` block exits
	})
	applyAllAndParse(t, mutator.ContextNil, aliased)
}

func TestContextNilCancelVarNotMutated(t *testing.T) {
	src := `package p

import "context"

func f(ctx context.Context, run func(any)) {
	sub, cancel := context.WithDeadline(ctx, 0)
	run(sub)
	run(cancel)
}
`
	// Parent `ctx` to WithDeadline is skipped (panics on nil); `sub` is mutated, never `cancel`.
	assertReplacements(t, mutator.ContextNil, src, []replacementCase{
		{"sub", "nil"},
	})
}

func TestContextNilRedeclarationRangeAndVarPair(t *testing.T) {
	src := `package p

import "context"

func f(
	ctx context.Context,
	enrich func(context.Context) (context.Context, error),
	children func(context.Context) []int,
	use func(any),
) {
	// Redeclaring param ctx in function body preserves varContext.
	ctx, err := enrich(ctx)
	_ = err
	use(ctx)

	// Redeclaring param ctx inside a FuncLit body also preserves varContext.
	fn := func(inner context.Context) {
		inner, err := enrich(inner)
		_ = err
		use(inner)
	}
	fn(ctx)

	// Redeclaring local ctx in the same block preserves varContext.
	{
		local := context.Background()
		local, err := enrich(local)
		_ = err
		use(local)
	}

	// RangeStmt.X evaluates in the outer scope before Key/Value shadow it.
	for _, ctx := range children(ctx) {
		use(ctx)
	}
	// Plain assignment range (=, not :=) does not shadow outer ctx.
	for _, ctx = range []context.Context{ctx} {
		use(ctx)
	}

	// var-pair context constructor binds 1st name as varContext, 2nd as varOther.
	var sub, cancel = context.WithCancel(ctx)
	use(sub)
	use(cancel)
	{
		// 2nd name of var-pair shadows outer ctx as varOther (CancelFunc).
		var _, ctx = context.WithCancel(ctx)
		use(ctx)
	}
}
`
	assertReplacements(t, mutator.ContextNil, src, []replacementCase{
		{"ctx", "nil"},   // enrich(ctx)
		{"ctx", "nil"},   // use(ctx) after redecl
		{"inner", "nil"}, // enrich(inner)
		{"inner", "nil"}, // use(inner) after redecl in FuncLit
		{"ctx", "nil"},   // fn(ctx)
		{"local", "nil"}, // enrich(local)
		{"local", "nil"}, // use(local) after local redecl
		{"ctx", "nil"},   // children(ctx) in RangeStmt.X
		{"ctx", "nil"},   // use(ctx) inside assignment-range (`=`)
		{"sub", "nil"},   // use(sub) from var pair
	})
	applyAllAndParse(t, mutator.ContextNil, src)
}

func TestErrorGuard(t *testing.T) {
	src := `package p

import "context"

type result struct {
	runErr error
	Error  *int
}

type argErr struct{}

func (argErr) Err(int) *int { return nil }

func f(e error, x *int, ctx context.Context, r result, a argErr, do func() error) error {
	// Bare if err != nil (no else, non-call) is skipped (covered by BRANCH_IF).
	if e != nil {
		return e
	}
	// if err != nil with else IS mutated (distinct from BRANCH_IF).
	if e != nil {
		return e
	} else {
		_ = x
	}
	if nil == e {
		return nil
	}
	if err := do(); err != nil {
		return err
	} else {
		_ = err
	}
	if readErr := do(); readErr == nil {
		return nil
	}
	if (r.runErr != nil) {
		return r.runErr
	} else {
		_ = x
	}
	// Call operand (zero-arg .Err()) IS mutated even without else.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Non-zero-arg .Err(arg) must be skipped even with else.
	if a.Err(1) != nil {
		return nil
	} else {
		_ = x
	}
	// Non-error nil checks must be skipped.
	if x != nil {
		return nil
	} else {
		_ = x
	}
	if r.Error == nil {
		return nil
	}
	if nil != nil {
		return nil
	} else {
		_ = x
	}
	if e != nil && x != nil {
		return e
	} else {
		_ = x
	}
	if true {
		return nil
	}
	return nil
}
`
	assertReplacements(t, mutator.ErrorGuard, src, []replacementCase{
		{"e != nil", "false"},
		{"nil == e", "true"},
		{"err != nil", "false"},
		{"readErr == nil", "true"},
		{"(r.runErr != nil)", "false"},
		{"ctx.Err() != nil", "false"},
	})
	applyAllAndParse(t, mutator.ErrorGuard, src)
}

func TestErrorGuardShadowingAndNamedTypes(t *testing.T) {
	// Parameter named `err` with explicit non-error type must NOT match (even
	// after a `:=` redeclaration in the same scope), while an inner if-init
	// shadowing `err` with an untyped call MUST match.
	src := `package p

func f(err *int, m map[string]*int, do func() error) {
	if err == nil {
		_ = err
	}
	err, ok := m["k"]
	_ = ok
	if err == nil {
		_ = err
	}
	if err := do(); err == nil {
		_ = err
	}
	// Explicit error variable shadows outer non-error x.
	var x *int
	if x == nil {
		_ = x
	}
	{
		var x error
		if x == nil {
			_ = x
		}
	}
	// Non-equality binary op (e.g. ordering) must be skipped.
	if 1 < 2 {
		_ = do
	}
	// Call expression with non-Err method must be skipped.
	if getPtr() == nil {
		_ = do
	}
	// Non-nil comparison (a != b) must be skipped.
	a, b := 1, 2
	if a != b {
		_ = a
	}
}

func getPtr() *int { return nil }
`
	assertReplacements(t, mutator.ErrorGuard, src, []replacementCase{
		{"err == nil", "true"},
		{"x == nil", "true"},
	})

	// File shadowing predeclared `error` type: `e error` is not predeclared error.
	shadowedErrType := `package p

type error *int

func f(e error) {
	if e == nil {
		_ = e
	}
}
`
	requireCandidates(t, mutator.ErrorGuard, shadowedErrType, 0)
}

func TestErrorGuardPropagatesScopedErrorCopy(t *testing.T) {
	src := `package p

func f(cause error) {
	copied := cause
	if copied == nil {
		_ = copied
	}
}
`
	assertReplacements(t, mutator.ErrorGuard, src, []replacementCase{
		{"copied == nil", "true"},
	})
}

func TestErrorGuardIfInitShadowsOuterErrorWithContext(t *testing.T) {
	src := `package p

import "context"

func f(e error, parent context.Context) {
	if e, cancel := context.WithCancel(parent); e == nil {
		defer cancel()
	}
	// Outside if-scope, e is error again.
	if e == nil {
		_ = e
	}
}
`
	assertReplacements(t, mutator.ErrorGuard, src, []replacementCase{
		{"e == nil", "true"},
	})
}

func TestSelectNested(t *testing.T) {
	src := `package p

func f(a, b, c chan int) {
	select {
	case <-a:
		select {
		case <-b:
		case <-c:
		}
	default:
	}
}
`
	requireCandidates(t, mutator.SelectCaseRemove, src, 3)
	requireCandidates(t, mutator.SelectDefaultRemove, src, 1)
}

func TestSelectOrphanLabelHandling(t *testing.T) {
	src := `package p

func soleRef(a, b chan int) {
loop:
	for {
		select {
		case <-a:
			break loop
		case <-b:
			break
		}
	}
}

func sharedRef(a, b chan int) {
loop:
	for {
		select {
		case <-a:
			break loop
		case <-b:
			break loop
		}
	}
}

func localLabelAndClosure(a chan int) {
outer:
	for {
		select {
		case <-a:
		inner:
			for {
				break inner
			}
			fn := func() {
			outer:
				for {
					select {
					case <-a:
						break outer
					default:
						return
					}
				}
			}
			fn()
		default:
			break outer
		}
	}
}
`
	// soleRef: case <-a (sole break loop) skipped; case <-b (unlabelled break) kept -> 1.
	// sharedRef: both cases share loop -> 2.
	// localLabelAndClosure: outer case <-a (defines inner, closure's outer is isolated) kept;
	// inner closure case <-a (sole break outer) skipped -> 1.
	// Total SELECT_CASE_REMOVE: 4.
	requireCandidates(t, mutator.SelectCaseRemove, src, 4)
	// localLabelAndClosure: outer default (sole break outer) skipped; inner closure default kept -> 1.
	requireCandidates(t, mutator.SelectDefaultRemove, src, 1)
	applyAllAndParse(t, mutator.SelectCaseRemove, src)
	applyAllAndParse(t, mutator.SelectDefaultRemove, src)
}

func TestScopeEdgeCasesForContextAndError(t *testing.T) {
	// Exercises receiver binding, named result binding, range-key shadowing,
	// multi-name var spec with 1 value, short decls with pair ctors of wrong
	// arity, 2nd-LHS shadowing of outer ctx, non-context selector types/calls,
	// non-error Ident types (any), ordering op against nil, non-Err method
	// call, and non-Ident/Selector/Call operand (IndexExpr).
	src := `package p

import (
	"context"
	"other"
)

type svc struct{}

func (err *svc) method(
	ctx context.Context,
	cancel context.CancelFunc,
	fake other.Context,
	otherVal any,
	xs []*int,
	run func(any),
) (resCtx context.Context, resErr error) {
	// Receiver named err is *svc (not error) -> skipped by ERROR_GUARD.
	if err == nil {
		_ = err
	}
	// Named result resCtx is context.Context -> mutated by CONTEXT_NIL.
	run(resCtx)
	// Named result resErr is error -> mutated by ERROR_GUARD.
	if resErr == nil {
		_ = resErr
	}
	// Wrong selector package or type name -> skipped by CONTEXT_NIL.
	run(cancel)
	run(fake)
	run(other.Background())
	run(context.Custom())

	// Range key shadows outer ctx.
	for ctx := range []int{1} {
		run(ctx)
	}
	// Multi-name var spec with fewer values than names.
	var v1, v2 = pair()
	run(v1)
	run(v2)

	// Pair constructor with wrong LHS/RHS arities must not bind as varContext.
	if true {
		single := context.WithCancel(ctx)
		run(single)
		a, b := context.WithCancel(ctx), 1
		run(a)
		run(b)
	}
	// 2nd LHS of pair constructor shadows outer ctx as varOther (CancelFunc).
	if true {
		_, ctx := context.WithCancel(ctx)
		run(ctx)
	}

	// Non-error predeclared ident type (any) must not match ERROR_GUARD.
	if otherVal == nil {
		_ = otherVal
	}
	// Non-equality op against nil with else (parses cleanly) -> skipped by ERROR_GUARD.
	if resErr > nil {
		_ = resErr
	} else {
		_ = resErr
	}
	// Selector calls whose method is not Err (both 1-arg and 0-arg) -> skipped by ERROR_GUARD.
	if ctx.Value("k") == nil {
		_ = ctx
	}
	if ctx.Done() == nil {
		_ = ctx
	}
	// IndexExpr compared to nil -> falls through isErrorExpr switch to return false.
	if xs[0] == nil {
		_ = xs
	}
	return resCtx, resErr
}

func pair() (int, int) { return 0, 0 }
`
	// CONTEXT_NIL hits only resCtx (WithCancel parent args are skipped).
	assertReplacements(t, mutator.ContextNil, src, []replacementCase{
		{"resCtx", "nil"},
	})
	// ERROR_GUARD hits only `resErr == nil`.
	assertReplacements(t, mutator.ErrorGuard, src, []replacementCase{
		{"resErr == nil", "true"},
	})
}
