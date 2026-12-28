package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gomutants/gomutants/internal/report"
)

func TestIntegrationSimple(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	dir, _ := os.Getwd()
	outPath := filepath.Join(t.TempDir(), "report.json")

	err := run(context.Background(), []string{
		"-w", "4",
		"-o", outPath,
		"./testdata/simple/",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	r := loadReport(t, outPath)

	// Expected: 68 total, 0 not covered (all positions in tested
	// files are testable thanks to the FilterByCoverage relaxation
	// that runs uninstrumented positions in tested files), 68 tested.
	// Every function in the fixture returns a value, so the return-value
	// mutators contribute 17 of those on their own.
	if r.MutantsTotal != 68 {
		t.Errorf("total=%d, want 68", r.MutantsTotal)
	}
	if r.MutantsNotCovered != 0 {
		t.Errorf("not_covered=%d, want 0", r.MutantsNotCovered)
	}

	// All mutants should be either killed, lived, or not viable.
	tested := r.MutantsKilled + r.MutantsLived + r.MutantsNotViable
	if tested != 68 {
		t.Errorf("tested=%d (killed=%d lived=%d not_viable=%d), want 68 total",
			tested, r.MutantsKilled, r.MutantsLived, r.MutantsNotViable)
	}

	// Efficacy should be > 80% (strong tests).
	if r.TestEfficacy < 80 {
		t.Errorf("efficacy=%.1f%%, want >= 80%%", r.TestEfficacy)
	}

	_ = dir
}

func TestIntegrationUntested(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	outPath := filepath.Join(t.TempDir(), "report.json")

	err := run(context.Background(), []string{
		"-w", "4",
		"-o", outPath,
		"./testdata/untested/",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	r := loadReport(t, outPath)

	// Expected: 17 total, 9 not covered. IsEven has no test, so all seven
	// of its mutants are uncovered — its two literals each emit
	// IntegerIncrement+IntegerDecrement alongside the original
	// ARITHMETIC_BASE / CONDITIONALS_NEGATION, plus RETURN_TRUE and
	// RETURN_FALSE on the returned comparison. The ninth is the RETURN_ZERO
	// on Max's `return b`, which TestMax's single direction never reaches.
	if r.MutantsTotal != 17 {
		t.Errorf("total=%d, want 17", r.MutantsTotal)
	}
	if r.MutantsNotCovered != 9 {
		t.Errorf("not_covered=%d, want 9", r.MutantsNotCovered)
	}

	// Weak tests — some mutants should survive.
	if r.MutantsLived == 0 {
		t.Error("expected some lived mutants with weak tests")
	}

	// Efficacy should be < 100% (intentionally weak tests).
	if r.TestEfficacy >= 100 {
		t.Errorf("efficacy=%.1f%%, want < 100%% with weak tests", r.TestEfficacy)
	}
}

func TestIntegrationDirectives(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	outPath := filepath.Join(t.TempDir(), "report.json")

	err := run(context.Background(), []string{
		"-w", "4",
		"--cache=off",
		"-o", outPath,
		"./testdata/directives/",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	r := loadReport(t, outPath)

	// Eight mutants are suppressed across the four directive forms:
	// 1× same-line on Add (scoped to ARITHMETIC_BASE);
	// 3× next-line on Sub (wildcard suppresses ARITHMETIC + INVERT_NEGATIVES
	//    + RETURN_ZERO);
	// 2× disable-func on Magic body (ARITHMETIC_BASE + RETURN_ZERO);
	// 2× disable-regexp on Mul's `return a * b` (ARITHMETIC_BASE + RETURN_ZERO).
	if r.MutantsSuppressed != 8 {
		t.Errorf("MutantsSuppressed=%d, want 8", r.MutantsSuppressed)
	}

	// Suppressed mutants must not roll into MutantsTotal. Add's directive
	// names ARITHMETIC_BASE only, so its RETURN_ZERO survives suppression
	// alongside both of Plain's.
	if r.MutantsTotal != 3 {
		t.Errorf("MutantsTotal=%d, want 3 (Plain's `+` and RETURN_ZERO, plus Add's RETURN_ZERO)", r.MutantsTotal)
	}
	if r.MutantsKilled != 3 {
		t.Errorf("MutantsKilled=%d, want 3", r.MutantsKilled)
	}

	// No suppressed mutant should appear in Files[].Mutations.
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			// Sub's `a - b` is on line 11; Magic's `a + b` is on line 18;
			// Mul's `a * b` is on line 28. Add's line-5 ARITHMETIC_BASE
			// is suppressed but a non-arithmetic mutator on the same line
			// (if any) would be allowed — the fixture has none.
			if m.Line == 5 && m.Type == "ARITHMETIC_BASE" {
				t.Errorf("Add line 5 ARITHMETIC_BASE should be suppressed: %+v", m)
			}
			if m.Line == 11 {
				t.Errorf("Sub line 11 should be suppressed: %+v", m)
			}
			if m.Line == 18 {
				t.Errorf("Magic line 18 (inside disable-func) should be suppressed: %+v", m)
			}
			if m.Line == 28 {
				t.Errorf("Mul line 28 (regexp match) should be suppressed: %+v", m)
			}
		}
	}
}

func loadReport(t *testing.T, path string) *report.Report {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading report: %v", err)
	}
	var r report.Report
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("parsing report: %v", err)
	}
	assertStableIDs(t, &r)
	return &r
}

// assertStableIDs holds the report-wide invariant every consumer of the
// `id` field depends on: each entry carries one, and no two entries share
// it. Run on every report the integration tests load, so any mutator or
// anchoring change that lets two mutants collapse onto one ID fails here
// rather than silently in a consumer.
func assertStableIDs(t *testing.T, r *report.Report) {
	t.Helper()
	seen := make(map[string]string)
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			if m.ID == "" {
				t.Errorf("%s:%d:%d (%s) has an empty id", f.FileName, m.Line, m.Column, m.Type)
				continue
			}
			if prev, dup := seen[m.ID]; dup {
				t.Errorf("duplicate id %q: %s and %s:%d:%d", m.ID, prev, f.FileName, m.Line, m.Column)
			}
			seen[m.ID] = fmt.Sprintf("%s:%d:%d", f.FileName, m.Line, m.Column)
		}
	}
}

// The --exclude-calls tests below run over testdata/excludecalls, where
// the same arithmetic appears both inside and outside excluded calls.
// Together they cover the three states a project can be in: the built-in
// set alone, the built-in set plus a project pattern, and the built-ins
// switched off.
//
// Fixture source lines, named so a fixture edit fails loudly here rather
// than silently weakening an assertion.
const (
	fxLogPrintfLine = 21 // log.Printf("...", done*100/total)
	fxReturnLine    = 22 // return done * 100 / total
	fxFatalfLine    = 30 // log.Fatalf("negative: %d", n*2)
	fxDebugLine     = 39 // l.Debug("sum", a+b)
	fxSubLine       = 40 // return a - b
)

// runExcludeCallsFixture runs the fixture package with extraArgs and
// returns the parsed report.
func runExcludeCallsFixture(t *testing.T, extraArgs ...string) *report.Report {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "report.json")
	args := append([]string{"-w", "4", "--cache=off", "-o", outPath}, extraArgs...)
	if err := run(context.Background(), append(args, "./testdata/excludecalls/")); err != nil {
		t.Fatalf("run: %v", err)
	}
	return loadReport(t, outPath)
}

// mutatedLines is the set of source lines still present in the report.
func mutatedLines(r *report.Report) map[int]bool {
	out := make(map[int]bool)
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			out[m.Line] = true
		}
	}
	return out
}

// TestIntegrationExcludeCallsDefaults pins the out-of-the-box behaviour:
// stdlib logging covered with no configuration, and the two families the
// built-in set deliberately leaves alone still mutated.
func TestIntegrationExcludeCallsDefaults(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	r := runExcludeCallsFixture(t)

	// Five mutants live inside Ratio's log.Printf call: the two arithmetic
	// operators, both literal steps on 100, and STATEMENT_REMOVE of the
	// call itself.
	if r.MutantsSuppressed != 5 {
		t.Errorf("MutantsSuppressed=%d, want 5", r.MutantsSuppressed)
	}
	// The fixture carries no directives, so the whole bucket is ours.
	if r.MutantsSuppressedByCalls != r.MutantsSuppressed {
		t.Errorf("MutantsSuppressedByCalls=%d, want all %d suppressions attributed to exclude-calls",
			r.MutantsSuppressedByCalls, r.MutantsSuppressed)
	}
	if r.MutantsTotal != 19 {
		t.Errorf("MutantsTotal=%d, want 19 (suppressed mutants leave the total)", r.MutantsTotal)
	}

	lines := mutatedLines(r)
	if lines[fxLogPrintfLine] {
		t.Errorf("line %d (log.Printf) should be suppressed by the built-in set", fxLogPrintfLine)
	}
	// The identical expression one line down is ordinary code.
	if !lines[fxReturnLine] {
		t.Errorf("line %d (return) must still be mutated", fxReturnLine)
	}
	// log.Fatal* is deliberately absent from the built-in set.
	if !lines[fxFatalfLine] {
		t.Errorf("line %d (log.Fatalf) must still be mutated — deleting it changes behaviour", fxFatalfLine)
	}
	// So are method-shaped globs like *.Debug.
	if !lines[fxDebugLine] {
		t.Errorf("line %d (l.Debug) must still be mutated without an opt-in pattern", fxDebugLine)
	}
}

// TestIntegrationExcludeCallsUserPatternExtends pins that a user list adds
// to the built-in set rather than replacing it.
func TestIntegrationExcludeCallsUserPatternExtends(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	r := runExcludeCallsFixture(t, "--exclude-calls", "*.Debug")

	// Two more from l.Debug: the `+` in its argument and STATEMENT_REMOVE
	// of the call.
	if r.MutantsSuppressed != 7 {
		t.Errorf("MutantsSuppressed=%d, want 7", r.MutantsSuppressed)
	}
	if r.MutantsTotal != 17 {
		t.Errorf("MutantsTotal=%d, want 17", r.MutantsTotal)
	}

	lines := mutatedLines(r)
	if lines[fxDebugLine] {
		t.Errorf("line %d (l.Debug) should be suppressed by the user pattern", fxDebugLine)
	}
	// The user list must not have replaced the built-in one.
	if lines[fxLogPrintfLine] {
		t.Errorf("line %d (log.Printf) should still be suppressed by the built-in set", fxLogPrintfLine)
	}
	if !lines[fxSubLine] {
		t.Errorf("line %d (return) must still be mutated", fxSubLine)
	}
}

// TestIntegrationExcludeCallsDefaultsOff pins the escape hatch: with the
// built-ins off and no user list, every mutant is back in the run.
func TestIntegrationExcludeCallsDefaultsOff(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	r := runExcludeCallsFixture(t, "--exclude-calls-defaults=false")

	if r.MutantsSuppressed != 0 {
		t.Errorf("MutantsSuppressed=%d, want 0 with the built-ins off", r.MutantsSuppressed)
	}
	if r.MutantsTotal != 24 {
		t.Errorf("MutantsTotal=%d, want 24 (every mutant back in the run)", r.MutantsTotal)
	}
	lines := mutatedLines(r)
	if !lines[fxLogPrintfLine] || !lines[fxDebugLine] {
		t.Errorf("both call lines must be mutated with the built-ins off, got lines %v", lines)
	}
}

// TestIntegrationMutantsKeepUsesCompiling pins that a mutant is judged by
// the tests, not by Go's unused checks: RETURN_ZERO on Label drops the
// package's only use of strconv, and on Twice the only read of m, which
// `go build` rejects, so before patch.ApplyMutant put the names back to use
// both read NOT VIABLE and the weak test they expose went unreported.
// TestWeak asserts nothing about either value, so both must live.
//
// The ARITHMETIC_BASE on Label's string `+` is the opposite case, and the
// one gremlins#321 reports KILLED: `-` is undefined on strings, so the
// mutation itself doesn't compile and must stay NOT VIABLE.
func TestIntegrationMutantsKeepUsesCompiling(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	outPath := filepath.Join(t.TempDir(), "report.json")
	if err := run(context.Background(), []string{
		"-w", "1", "--cache=off", "-o", outPath,
		"./testdata/unusedimport/",
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	want := map[string]string{
		"testdata/unusedimport/unusedimport.go:Label:RETURN_ZERO#1":     "LIVED",
		"testdata/unusedimport/unusedimport.go:Twice:RETURN_ZERO#1":     "LIVED",
		"testdata/unusedimport/unusedimport.go:Label:ARITHMETIC_BASE#1": "NOT VIABLE",
	}
	for _, f := range loadReport(t, outPath).Files {
		for _, m := range f.Mutations {
			status, ok := want[m.ID]
			if !ok {
				continue
			}
			delete(want, m.ID)
			if m.Status != status {
				t.Errorf("%s (%q -> %q) = %s, want %s", m.ID, m.Original, m.Replacement, m.Status, status)
			}
		}
	}
	for id := range want {
		t.Errorf("no mutant %s in the report", id)
	}
}

func TestIntegrationIdiomatic(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	outPath := filepath.Join(t.TempDir(), "report.json")
	if err := run(context.Background(), []string{
		"-w", "4", "--cache=off",
		"--only", "GOROUTINE_REMOVE,DEFER_REMOVE,SELECT_CASE_REMOVE,SELECT_DEFAULT_REMOVE,CONTEXT_NIL,ERROR_GUARD",
		"-o", outPath,
		"./testdata/idiomatic/",
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	r := loadReport(t, outPath)
	seen := make(map[string]string)
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			seen[m.Type] = m.Status
			if m.Status != "KILLED" {
				t.Errorf("%s (%s: %q -> %q) = %s, want KILLED", m.ID, m.Type, m.Original, m.Replacement, m.Status)
			}
		}
	}
	for _, typ := range []string{
		"GOROUTINE_REMOVE",
		"DEFER_REMOVE",
		"SELECT_CASE_REMOVE",
		"SELECT_DEFAULT_REMOVE",
		"CONTEXT_NIL",
		"ERROR_GUARD",
	} {
		if _, ok := seen[typ]; !ok {
			t.Errorf("expected at least one %s mutant in report", typ)
		}
	}
}

type baselineFixture struct {
	t        *testing.T
	dir      string
	basePath string
	outPath  string
}

func (f *baselineFixture) write(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *baselineFixture) run(extra ...string) (string, string, error) {
	var outBuf, errBuf bytes.Buffer
	stdout, stderr = &outBuf, &errBuf
	args := append([]string{"-w", "2", "--cache=off", "--only", "ARITHMETIC_BASE", "-o", f.outPath}, extra...)
	args = append(args, "./...")
	err := run(context.Background(), args)
	return outBuf.String(), errBuf.String(), err
}

func (f *baselineFixture) loadEntries() []report.BaselineEntry {
	f.t.Helper()
	b, err := report.LoadBaseline(f.basePath, "example.com/baselinetest")
	if err != nil {
		f.t.Fatalf("LoadBaseline: %v", err)
	}
	return b.Entries
}

func TestIntegrationBaselineLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	origOut, origErr := stdout, stderr
	t.Cleanup(func() { stdout, stderr = origOut, origErr })

	f := &baselineFixture{
		t:        t,
		dir:      dir,
		basePath: filepath.Join(dir, ".gomutants-baseline.json"),
		outPath:  filepath.Join(dir, "report.json"),
	}
	f.write("go.mod", "module example.com/baselinetest\n\ngo 1.24\n")

	assertBaselineBootstrapAndCheck(f)
	assertBaselineRegressionAndForce(f)
	assertBaselineRatchet(f)
	assertBaselineIDChurn(f)
	assertBaselineOrdinalShift(f)
}

func assertBaselineBootstrapAndCheck(f *baselineFixture) {
	f.write("math.go", `package baselinetest

var initVal int

func init() {
	initVal = 1 + 0
}

func Add(a, b int) int {
	return a + b
}
`)
	f.write("math_test.go", `package baselinetest

import "testing"

func TestAdd(t *testing.T) {
	_ = Add(0, 0)
	_ = initVal
}
`)

	if _, _, err := f.run("--baseline", f.basePath, "--baseline-update"); err != nil {
		f.t.Fatalf("bootstrap --baseline-update: %v", err)
	}
	if entries := f.loadEntries(); len(entries) != 2 {
		f.t.Fatalf("bootstrap entries = %+v, want 2", entries)
	}

	outStr, _, err := f.run("--baseline", f.basePath, "--annotations=github")
	if err != nil {
		f.t.Fatalf("baselined check should pass: %v", err)
	}
	if strings.Contains(outStr, "::warning ") {
		f.t.Errorf("baselined survivors should not emit GitHub annotations:\n%s", outStr)
	}
	r := loadReport(f.t, f.outPath)
	if r.Baseline == nil || r.Baseline.Matched != 2 || r.Baseline.New != 0 {
		f.t.Fatalf("report.Baseline = %+v, want matched=2 new=0", r.Baseline)
	}
}

func assertBaselineRegressionAndForce(f *baselineFixture) {
	f.write("math.go", `package baselinetest

var initVal int

func init() {
	initVal = 1 + 0
}

func Add(a, b int) int {
	return a + b
}

func Sub(a, b int) int {
	return a - b
}
`)
	f.write("math_test.go", `package baselinetest

import "testing"

func TestMath(t *testing.T) {
	_ = Add(0, 0)
	_ = Sub(0, 0)
	_ = initVal
}
`)

	outStr, _, err := f.run("--baseline", f.basePath, "--annotations=github")
	if gotCode := exitCodeForError(err); gotCode != exitCodeEfficacy {
		f.t.Fatalf("new survivor exit code = %d (err=%v), want %d", gotCode, err, exitCodeEfficacy)
	}
	if strings.Count(outStr, "::warning ") != 1 {
		f.t.Errorf("expected exactly 1 GitHub annotation for the new survivor, got:\n%s", outStr)
	}

	beforeBytes, err := os.ReadFile(f.basePath)
	if err != nil {
		f.t.Fatal(err)
	}
	_, _, err = f.run("--baseline", f.basePath, "--baseline-update")
	if gotCode := exitCodeForError(err); gotCode != exitCodeEfficacy {
		f.t.Fatalf("refused --baseline-update exit code = %d (err=%v), want %d", gotCode, err, exitCodeEfficacy)
	}
	afterBytes, err := os.ReadFile(f.basePath)
	if err != nil {
		f.t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		f.t.Error("refused --baseline-update modified baseline file")
	}

	if _, _, err := f.run("--baseline", f.basePath, "--baseline-update", "--baseline-force"); err != nil {
		f.t.Fatalf("forced update: %v", err)
	}
	if entries := f.loadEntries(); len(entries) != 3 {
		f.t.Fatalf("after forced update: len=%d, want 3", len(entries))
	}
}

func assertBaselineRatchet(f *baselineFixture) {
	f.write("math_test.go", `package baselinetest

import "testing"

func TestMath(t *testing.T) {
	_ = Add(0, 0)
	if Sub(5, 3) != 2 {
		t.Fatal("wrong sub")
	}
	_ = initVal
}
`)
	if _, _, err := f.run("--baseline", f.basePath, "--baseline-update"); err != nil {
		f.t.Fatalf("ratchet update: %v", err)
	}
	if entries := f.loadEntries(); len(entries) != 2 {
		f.t.Fatalf("after ratchet: entries=%+v, want 2", entries)
	}
}

func assertBaselineIDChurn(f *baselineFixture) {
	f.write("math.go", `package baselinetest

var initVal int

func init() {}

func init() {
	initVal = 1 + 0
}

func Sum(a, b int) int {
	return a + b
}

func Sub(a, b int) int {
	return a - b
}
`)
	f.write("math_test.go", `package baselinetest

import "testing"

func TestMath(t *testing.T) {
	_ = Sum(0, 0)
	if Sub(5, 3) != 2 {
		t.Fatal("wrong sub")
	}
	_ = initVal
}
`)
	// Check mode treats suspected ID-churn pairings as New (exit 10) with stderr
	// diagnostics so a delete+add regression can never silently pass CI.
	_, errStr, err := f.run("--baseline", f.basePath)
	if gotCode := exitCodeForError(err); gotCode != exitCodeEfficacy {
		f.t.Fatalf("ID-churn check exit code = %d (err=%v), want %d", gotCode, err, exitCodeEfficacy)
	}
	if !strings.Contains(errStr, "repeated-decl-shift") || !strings.Contains(errStr, "function-renamed") {
		f.t.Errorf("expected both churn warnings on stderr, got:\n%s", errStr)
	}

	// --baseline-update refuses function-renamed without --baseline-force.
	if _, _, err := f.run("--baseline", f.basePath, "--baseline-update"); exitCodeForError(err) != exitCodeEfficacy {
		f.t.Fatalf("function-renamed update without force: err=%v, want exit %d", err, exitCodeEfficacy)
	}

	// --baseline-update --baseline-force accepts the rename alongside the init shift.
	if _, _, err := f.run("--baseline", f.basePath, "--baseline-update", "--baseline-force"); err != nil {
		f.t.Fatalf("ID-churn forced update: %v", err)
	}
	var gotIDs []string
	for _, e := range f.loadEntries() {
		gotIDs = append(gotIDs, e.ID)
	}
	joined := strings.Join(gotIDs, ",")
	if !strings.Contains(joined, "math.go:Sum:ARITHMETIC_BASE#1") || !strings.Contains(joined, "math.go:init~2:ARITHMETIC_BASE#1") {
		f.t.Errorf("refreshed baseline IDs = %v, want Sum and init~2", gotIDs)
	}

	// Follow-up check mode now passes with exit 0.
	if _, _, err := f.run("--baseline", f.basePath); err != nil {
		f.t.Fatalf("check after ID-churn refresh should pass: %v", err)
	}
}

func assertBaselineOrdinalShift(f *baselineFixture) {
	// Inserting a tested multiplication before Sum's baselined `+` causes an
	// ordinal-shift (#1 -> #2) that --baseline-update refreshes without --baseline-force.
	f.write("math.go", `package baselinetest

var initVal int

func init() {}

func init() {
	initVal = 1 + 0
}

func Sum(a, b int) int {
	if a*2 == 4 {
		return 100
	}
	return a + b
}

func Sub(a, b int) int {
	return a - b
}
`)
	f.write("math_test.go", `package baselinetest

import "testing"

func TestMath(t *testing.T) {
	if Sum(2, 0) != 100 {
		t.Fatal("expected guard")
	}
	_ = Sum(0, 0)
	if Sub(5, 3) != 2 {
		t.Fatal("wrong sub")
	}
	_ = initVal
}
`)
	_, errStr, err := f.run("--baseline", f.basePath)
	if exitCodeForError(err) != exitCodeEfficacy || !strings.Contains(errStr, "ordinal-shift") {
		f.t.Fatalf("ordinal-shift check: err=%v stderr=%q", err, errStr)
	}
	if _, _, err := f.run("--baseline", f.basePath, "--baseline-update"); err != nil {
		f.t.Fatalf("ordinal-shift refresh without force: %v", err)
	}
	var gotIDs []string
	for _, e := range f.loadEntries() {
		gotIDs = append(gotIDs, e.ID)
	}
	if !strings.Contains(strings.Join(gotIDs, ","), "math.go:Sum:ARITHMETIC_BASE#2") {
		f.t.Errorf("ordinal-shift refreshed IDs = %v, want Sum:ARITHMETIC_BASE#2", gotIDs)
	}
}

func TestIntegrationShardingParity(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	tmp := t.TempDir()
	unshardedOut := filepath.Join(tmp, "unsharded.json")
	unshardedStryker := filepath.Join(tmp, "unsharded-stryker.json")
	unshardedBase := filepath.Join(tmp, "unsharded-baseline.json")

	// 1. Run unsharded across two packages (simple + crossfile) with arithmetic+comparison.
	targets := []string{"./testdata/simple", "./testdata/crossfile"}
	baseArgs := []string{"-w", "2", "--cache=off", "--only", "ARITHMETIC_BASE,CONDITIONALS_BOUNDARY"}

	err := run(context.Background(), append(append([]string{}, baseArgs...),
		"-o", unshardedOut,
		"--stryker-output", unshardedStryker,
		"--baseline", unshardedBase,
		"--baseline-update",
		targets[0], targets[1],
	))
	if err != nil {
		t.Fatalf("unsharded run: %v", err)
	}
	want := loadReport(t, unshardedOut)

	// 2. Run 3 shards independently with per-shard JSON, Stryker, and cache outputs.
	const totalShards = 3
	shardReports := make([]string, totalShards)
	shardStrykers := make([]string, totalShards)
	shardCaches := make([]string, totalShards)
	for i := range totalShards {
		idx := i + 1
		shardReports[i] = filepath.Join(tmp, fmt.Sprintf("shard-%d.json", idx))
		shardStrykers[i] = filepath.Join(tmp, fmt.Sprintf("stryker-%d.json", idx))
		shardCaches[i] = filepath.Join(tmp, fmt.Sprintf("cache-%d.json", idx))
		err := run(context.Background(), []string{
			"-w", "2",
			"--only", "ARITHMETIC_BASE,CONDITIONALS_BOUNDARY",
			"--shard", fmt.Sprintf("%d/%d", idx, totalShards),
			"-o", shardReports[i],
			"--stryker-output", shardStrykers[i],
			"--cache", shardCaches[i],
			targets[0], targets[1],
		})
		if err != nil {
			t.Fatalf("shard %d/%d run: %v", idx, totalShards, err)
		}
	}

	// 3. Merge all shards (JSON + Stryker + HTML + cache + baseline bootstrap).
	mergedOut := filepath.Join(tmp, "merged.json")
	mergedStryker := filepath.Join(tmp, "merged-stryker.json")
	mergedHTML := filepath.Join(tmp, "merged.html")
	mergedCache := filepath.Join(tmp, "merged-cache.json")
	mergedBase := filepath.Join(tmp, "merged-baseline.json")

	// Pass shard-2 first to verify a partial-package shard's coverage profile
	// never poisons the merged cache for a full-scope follow-up run.
	reversedCaches := []string{shardCaches[1], shardCaches[2], shardCaches[0]}
	mergeArgs := []string{
		"merge",
		"-o", mergedOut,
		"--stryker-in", strings.Join(shardStrykers, ","),
		"--stryker-output", mergedStryker,
		"--html-output", mergedHTML,
		"--cache-in", strings.Join(reversedCaches, ","),
		"--cache-out", mergedCache,
		"--baseline", mergedBase,
		"--baseline-update",
	}
	mergeArgs = append(mergeArgs, shardReports...)
	if err := run(context.Background(), mergeArgs); err != nil {
		t.Fatalf("gomutants merge: %v", err)
	}

	got := loadReport(t, mergedOut)
	if got.MutantsTotal != want.MutantsTotal ||
		got.MutantsKilled != want.MutantsKilled ||
		got.MutantsLived != want.MutantsLived ||
		got.MutantsNotCovered != want.MutantsNotCovered ||
		got.MutantsNotViable != want.MutantsNotViable ||
		got.MutantsTimedOut != want.MutantsTimedOut ||
		got.MutantsSuppressed != want.MutantsSuppressed ||
		got.TestEfficacy != want.TestEfficacy ||
		got.MutationsCoverage != want.MutationsCoverage {
		t.Fatalf("merged report mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
	if got.Shard != nil || got.ShardScope != nil {
		t.Fatalf("merged report should omit shard metadata: %+v", got)
	}

	// Baselines bootstrapped unsharded vs via merge must be identical.
	wantBaseBytes, err := os.ReadFile(unshardedBase)
	if err != nil {
		t.Fatal(err)
	}
	gotBaseBytes, err := os.ReadFile(mergedBase)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wantBaseBytes, gotBaseBytes) {
		t.Errorf("baseline mismatch:\nwant:\n%s\ngot:\n%s", wantBaseBytes, gotBaseBytes)
	}

	// Merged HTML exists and embeds the Stryker JSON.
	htmlBytes, err := os.ReadFile(mergedHTML)
	if err != nil || !strings.Contains(string(htmlBytes), "mutation-test-report-app") {
		t.Fatalf("merged HTML invalid: err=%v len=%d", err, len(htmlBytes))
	}

	// Merged cache must yield 100% cache reuse on a follow-up unsharded run.
	warmOut := filepath.Join(tmp, "warm.json")
	if err := run(context.Background(), []string{
		"-w", "2",
		"--only", "ARITHMETIC_BASE,CONDITIONALS_BOUNDARY",
		"--cache", mergedCache,
		"-o", warmOut,
		targets[0], targets[1],
	}); err != nil {
		t.Fatalf("warm run with merged cache: %v", err)
	}
	warm := loadReport(t, warmOut)
	if warm.MutantsCached != want.MutantsTotal-want.MutantsNotCovered {
		t.Errorf("warm cached = %d, want %d (all covered mutants reused from merged cache)",
			warm.MutantsCached, want.MutantsTotal-want.MutantsNotCovered)
	}
}
