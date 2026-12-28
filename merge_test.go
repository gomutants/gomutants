package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/report"
)

func writeTestShardReport(t *testing.T, path string, r *report.Report) {
	t.Helper()
	if err := report.WriteJSON(r, path); err != nil {
		t.Fatal(err)
	}
}

func mustWriteMergeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertContains(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("output missing %q:\n%s", want, got)
	}
}

func assertNotContains(t *testing.T, got, unwanted string) {
	t.Helper()
	if strings.Contains(got, unwanted) {
		t.Errorf("output unexpectedly contains %q:\n%s", unwanted, got)
	}
}

func assertRunExitCode(t *testing.T, args []string, wantCode int) error {
	t.Helper()
	err := run(context.Background(), args)
	if err == nil {
		t.Fatalf("run(%v): expected exit %d error, got nil", args, wantCode)
	}
	if gotCode := exitCodeForError(err); gotCode != wantCode {
		t.Fatalf("run(%v): exit code = %d, want %d (err=%v)", args, gotCode, wantCode, err)
	}
	return err
}

func assertWrappedPathError(t *testing.T, err error, wantSub string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", wantSub)
	}
	assertContains(t, err.Error(), wantSub)
	var pe *os.PathError
	if !errors.As(err, &pe) {
		t.Errorf("expected wrapped *os.PathError, got %T (%v)", err, err)
	}
}

func makeTestShardReports(t *testing.T, dir string, scope *report.ShardScopeReport) (string, string) {
	t.Helper()
	r1 := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 2, Col: 1, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusLived},
	}, "example.com/m", time.Second, 0, 0)
	r1.Shard = &report.ShardReport{Index: 1, Total: 2}
	r1.ShardScope = scope

	r2 := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#2", RelFile: "a.go", Line: 3, Col: 1, Type: mutator.ArithmeticBase, Original: "-", Replacement: "+", Status: mutator.StatusKilled},
	}, "example.com/m", time.Second, 0, 0)
	r2.Shard = &report.ShardReport{Index: 2, Total: 2}
	r2.ShardScope = scope

	p1 := filepath.Join(dir, "s1.json")
	p2 := filepath.Join(dir, "s2.json")
	writeTestShardReport(t, p1, r1)
	writeTestShardReport(t, p2, r2)
	return p1, p2
}

func TestParseMergeFlagsDefaultsAndFlags(t *testing.T) {
	var helpBuf bytes.Buffer
	if _, err := parseMergeFlags([]string{"--help"}, &helpBuf); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	assertContains(t, helpBuf.String(), "Usage of gomutants merge")

	var buf bytes.Buffer
	defaults, err := parseMergeFlags([]string{"a.json"}, &buf)
	if err != nil {
		t.Fatalf("parseMergeFlags defaults: %v", err)
	}
	if defaults.thresholdEfficacy != 0 || defaults.thresholdMcover != 0 {
		t.Errorf("default thresholds = (%v, %v), want (0, 0)", defaults.thresholdEfficacy, defaults.thresholdMcover)
	}
	if defaults.quiet || defaults.outputSet {
		t.Errorf("default quiet=%v outputSet=%v, want false", defaults.quiet, defaults.outputSet)
	}

	opts, err := parseMergeFlags([]string{
		"--output=custom.json",
		"--quiet",
		"--baseline=b.json",
		"--baseline-update",
		"--baseline-force",
		"a.json",
	}, &buf)
	if err != nil {
		t.Fatalf("parseMergeFlags long flags: %v", err)
	}
	if opts.output != "custom.json" || !opts.outputSet || !opts.quiet || !opts.baselineUpdate || !opts.baselineForce {
		t.Errorf("parsed opts = %+v", opts)
	}
}

func TestRunMergeFlagValidation(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	if err := run(context.Background(), []string{"merge", "--help"}); err != nil {
		t.Fatalf("merge --help: %v", err)
	}
	assertContains(t, errBuf.String(), "Usage of gomutants merge")

	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{"no inputs", []string{"merge"}, "at least one input"},
		{"unknown flag", []string{"merge", "--bogus"}, "flag provided but not defined"},
		{"bad annotations", []string{"merge", "--annotations=sarif", "a.json"}, "not recognized"},
		{"stryker-output without stryker-in", []string{"merge", "--stryker-output=s.json", "a.json"}, "require --stryker-in"},
		{"html-output without stryker-in", []string{"merge", "--html-output=r.html", "a.json"}, "require --stryker-in"},
		{"stryker-in without output", []string{"merge", "--stryker-in=s1.json"}, "requires --stryker-output"},
		{"cache-out without cache-in", []string{"merge", "--cache-out=c.json", "a.json"}, "requires --cache-in"},
		{"cache-in without cache-out", []string{"merge", "--cache-in=c1.json"}, "requires --cache-out"},
		{"annotations without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--annotations=github"}, "require positional JSON report"},
		{"threshold-efficacy without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--threshold-efficacy=1"}, "require positional JSON report"},
		{"threshold-mcover without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--threshold-mcover=1"}, "require positional JSON report"},
		{"baseline without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--baseline=b.json"}, "require positional JSON report"},
		{"baseline-update without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--baseline-update"}, "require positional JSON report"},
		{"baseline-force without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--baseline-force"}, "require positional JSON report"},
		{"output without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "-o=out.json"}, "require positional JSON report"},
		{"baseline-force without update", []string{"merge", "--baseline=b.json", "--baseline-force", "a.json"}, "--baseline-force requires --baseline-update"},
		{"baseline-update without baseline", []string{"merge", "--baseline-update", "a.json"}, "--baseline-update requires --baseline"},
		{"baseline-update with allow-incomplete", []string{"merge", "--baseline=b.json", "--baseline-update", "--allow-incomplete", "a.json"}, "cannot be used with --allow-incomplete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := assertRunExitCode(t, tc.args, exitCodeUsageError)
			assertContains(t, err.Error(), tc.wantSub)
		})
	}
}

func setupFullFlowFixtures(t *testing.T, dir string) (p1, p2, st1, st2, c1Path, c2Path string) {
	t.Helper()
	srcA := filepath.Join(dir, "a.go")
	mustWriteMergeFile(t, srcA, "package m\nfunc F(x int) int { return x + 1 }\n")

	scope := &report.ShardScopeReport{InScopeFiles: []string{"a.go"}}
	r1 := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 2, Col: 32, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusKilled},
	}, "example.com/m", 2*time.Second, 0, 0)
	r1.Shard = &report.ShardReport{Index: 1, Total: 2}
	r1.ShardScope = scope

	r2 := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#2", RelFile: "a.go", Line: 2, Col: 34, Type: mutator.ArithmeticBase, Original: "1", Replacement: "2", Status: mutator.StatusLived},
		{StableID: "a.go:F:ARITHMETIC_BASE#3", RelFile: "a.go", Line: 2, Col: 35, Type: mutator.ArithmeticBase, Original: "x", Replacement: "0", Status: mutator.StatusNotCovered},
	}, "example.com/m", 5*time.Second, 1, 0)
	r2.Shard = &report.ShardReport{Index: 2, Total: 2}
	r2.ShardScope = scope
	r2.SuppressedIDs = []string{"a.go:F:BRANCH_IF#1"}

	p1 = filepath.Join(dir, "shard-1.json")
	p2 = filepath.Join(dir, "shard-2.json")
	writeTestShardReport(t, p1, r1)
	writeTestShardReport(t, p2, r2)

	st1 = filepath.Join(dir, "stryker-1.json")
	st2 = filepath.Join(dir, "stryker-2.json")
	if err := report.WriteStryker(st1, []mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", File: srcA, RelFile: "a.go", Line: 2, Col: 32, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusKilled},
	}, dir, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := report.WriteStryker(st2, []mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#2", File: srcA, RelFile: "a.go", Line: 2, Col: 34, Type: mutator.ArithmeticBase, Original: "1", Replacement: "2", Status: mutator.StatusLived},
	}, dir, "1.0.0"); err != nil {
		t.Fatal(err)
	}

	c1Path = filepath.Join(dir, "c1.json")
	c2Path = filepath.Join(dir, "c2.json")
	hdr := cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m", ToolVersion: "dev"}
	c1 := hdr
	c1.Entries = []cache.Entry{{Status: "KILLED"}}
	c2 := hdr
	c2.Entries = []cache.Entry{{Status: "LIVED"}}
	c2.Entries[0].Line = 2
	if err := cache.Save(&c1, c1Path); err != nil {
		t.Fatal(err)
	}
	if err := cache.Save(&c2, c2Path); err != nil {
		t.Fatal(err)
	}
	return p1, p2, st1, st2, c1Path, c2Path
}

func TestRunMergeFullFlowJSONStrykerHTMLCacheAndThresholds(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	p1, p2, st1, st2, c1Path, c2Path := setupFullFlowFixtures(t, dir)

	mergedOut := filepath.Join(dir, "merged.json")
	strykerOut := filepath.Join(dir, "merged-stryker.json")
	htmlOut := filepath.Join(dir, "merged.html")
	cacheOut := filepath.Join(dir, "merged-cache.json")

	// Efficacy is 50%, so --threshold-efficacy 80 exits 10 while still writing all outputs & annotations.
	assertRunExitCode(t, []string{
		"merge",
		"-o", mergedOut,
		"--stryker-in", st1, "--stryker-in", st2,
		"--stryker-output", strykerOut,
		"--html-output", htmlOut,
		"--cache-in", c1Path + "," + c2Path,
		"--cache-out", cacheOut,
		"--annotations=github",
		"--threshold-efficacy=80",
		p1, p2,
	}, exitCodeEfficacy)

	gotOut := out.String()
	assertContains(t, gotOut, "(merge)")
	assertContains(t, gotOut, "Inputs: 2 reports (2 of 2 shards)")
	assertContains(t, gotOut, "Efficacy:")
	assertContains(t, gotOut, "Re-check a survivor:")
	assertContains(t, gotOut, "Report: "+mergedOut)
	assertContains(t, gotOut, "Stryker report: "+strykerOut)
	assertContains(t, gotOut, "HTML report: "+htmlOut)
	assertContains(t, gotOut, "Cache: "+cacheOut+" (2 entries)")
	assertContains(t, gotOut, "::warning file=a.go,line=2,col=34::")

	merged, err := report.ReadJSON(mergedOut)
	if err != nil {
		t.Fatalf("ReadJSON merged: %v", err)
	}
	if merged.MutantsTotal != 3 || merged.MutantsKilled != 1 || merged.MutantsLived != 1 || merged.MutantsNotCovered != 1 || merged.MutantsSuppressed != 1 {
		t.Fatalf("merged counts = %+v", merged)
	}
	for _, path := range []string{strykerOut, htmlOut} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("merged output %s missing: %v", path, err)
		}
	}
	rawCache, err := os.ReadFile(cacheOut)
	if err != nil {
		t.Fatalf("merged cache missing: %v", err)
	}
	var mc cache.Cache
	if err := json.Unmarshal(rawCache, &mc); err != nil || len(mc.Entries) != 2 {
		t.Fatalf("merged cache entries=%d err=%v", len(mc.Entries), err)
	}

	// Threshold mcover gate (exit 11) with --quiet suppresses header & info lines.
	out.Reset()
	assertRunExitCode(t, []string{"merge", "--quiet", "-o", mergedOut, "--threshold-mcover=90", p1, p2}, exitCodeMutantCoverage)
	assertNotContains(t, out.String(), "(merge)")
	assertNotContains(t, out.String(), "Report: ")

	// Standalone cache-only merge exits 0 without positional report files.
	if err := run(context.Background(), []string{"merge", "--cache-in", c1Path, "--cache-in", c2Path, "--cache-out", cacheOut}); err != nil {
		t.Fatalf("standalone cache merge: %v", err)
	}
}

func TestRunMergeInfraErrorWarning(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	r := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 2, Col: 1, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusInfraError},
	}, "example.com/m", time.Second, 0, 0)
	inPath := filepath.Join(dir, "in.json")
	outPath := filepath.Join(dir, "out.json")
	writeTestShardReport(t, inPath, r)

	if err := run(context.Background(), []string{"merge", "--output", outPath, inPath}); err != nil {
		t.Fatalf("merge infra-error report: %v", err)
	}
	assertContains(t, errBuf.String(), "INFRA ERROR")
	merged, err := report.ReadJSON(outPath)
	if err != nil || merged.MutantsInfraError != 1 {
		t.Fatalf("merged infra errors = %+v err=%v", merged, err)
	}
}

func TestRunMergeBaselineCheckUpdateAndRatchet(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	mustWriteMergeFile(t, filepath.Join(dir, "go.mod"), "module example.com/m\n\ngo 1.26.10\n")
	mustWriteMergeFile(t, filepath.Join(dir, "a.go"), "package m\n")
	mustWriteMergeFile(t, filepath.Join(dir, "excl.go"), "package m\n")
	getwdFunc = func() (string, error) { return dir, nil }

	scope := &report.ShardScopeReport{
		InScopeFiles:  []string{"a.go"},
		ExcludedFiles: []string{"excl.go"},
		EnabledTypes:  []string{"ARITHMETIC_BASE"},
	}
	p1, p2 := makeTestShardReports(t, dir, scope)
	basePath := filepath.Join(dir, "baseline.json")
	mergedOut := filepath.Join(dir, "merged.json")

	// Missing baseline in check mode -> exit 2 with actionable hint.
	err := assertRunExitCode(t, []string{"merge", "-o", mergedOut, "--baseline", basePath, p1, p2}, exitCodeUsageError)
	assertContains(t, err.Error(), "run with --baseline-update to create it")

	// Bootstrap baseline via --baseline-update -> exit 0 without action hints.
	out.Reset()
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, "--baseline-update", p1, p2}); err != nil {
		t.Fatalf("baseline bootstrap: %v", err)
	}
	assertNotContains(t, out.String(), "New surviving mutants")
	assertNotContains(t, out.String(), "Re-check a survivor:")

	loaded, err := report.LoadBaseline(basePath, "example.com/m")
	if err != nil || len(loaded.Entries) != 1 || loaded.Entries[0].ID != "a.go:F:ARITHMETIC_BASE#1" {
		t.Fatalf("bootstrapped baseline = %+v err=%v", loaded, err)
	}

	// Check mode against bootstrapped baseline -> exit 0, annotation skipped.
	out.Reset()
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, "--annotations=github", p1, p2}); err != nil {
		t.Fatalf("baseline check: %v", err)
	}
	assertNotContains(t, out.String(), "::warning ")

	// Seed an excluded-file entry into the baseline; --baseline-update prunes it.
	loaded.Entries = append(loaded.Entries, report.BaselineEntry{ID: "excl.go:G:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"})
	if err := report.SaveBaseline(loaded, basePath); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, "--baseline-update", p1, p2}); err != nil {
		t.Fatalf("baseline ratchet excluded file: %v", err)
	}
	loaded, err = report.LoadBaseline(basePath, "example.com/m")
	if err != nil || len(loaded.Entries) != 1 {
		t.Fatalf("expected excluded file entry pruned, got %+v err=%v", loaded, err)
	}
}

func TestRunMergeBaselinePartialAndIncompleteScopes(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	mustWriteMergeFile(t, filepath.Join(dir, "go.mod"), "module example.com/m\n\ngo 1.26.10\n")
	mustWriteMergeFile(t, filepath.Join(dir, "a.go"), "package m\n")
	getwdFunc = func() (string, error) { return dir, nil }

	basePath := filepath.Join(dir, "baseline.json")
	if err := report.SaveBaseline(&report.Baseline{
		SchemaVersion: report.BaselineSchemaVersion,
		GoModule:      "example.com/m",
		Entries:       []report.BaselineEntry{{ID: "a.go:F:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"}},
	}, basePath); err != nil {
		t.Fatal(err)
	}

	// PartialScope shards allow check mode (exit 0) but refuse --baseline-update (exit 2).
	partialScope := &report.ShardScopeReport{InScopeFiles: []string{"a.go"}, PartialScope: true}
	pp1, pp2 := makeTestShardReports(t, dir, partialScope)
	mergedOut := filepath.Join(dir, "partial-merged.json")
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, pp1, pp2}); err != nil {
		t.Fatalf("partial scope baseline check: %v", err)
	}
	assertRunExitCode(t, []string{"merge", "-o", mergedOut, "--baseline", basePath, "--baseline-update", pp1, pp2}, exitCodeUsageError)

	// Incomplete shard merge (--allow-incomplete) preserves missing-shard baseline entries (Resolved == 0).
	fullDir := filepath.Join(dir, "full")
	if err := os.MkdirAll(fullDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, p2 := makeTestShardReports(t, fullDir, &report.ShardScopeReport{InScopeFiles: []string{"a.go"}})
	incOut := filepath.Join(dir, "incomplete-merged.json")
	if err := run(context.Background(), []string{"merge", "-o", incOut, "--allow-incomplete", "--baseline", basePath, p2}); err != nil {
		t.Fatalf("incomplete baseline check: %v", err)
	}
	incMerged, err := report.ReadJSON(incOut)
	if err != nil {
		t.Fatalf("ReadJSON incomplete merged: %v", err)
	}
	if incMerged.Baseline == nil || incMerged.Baseline.Resolved != 0 {
		t.Fatalf("incomplete shard merge should preserve baseline entries, got %+v", incMerged.Baseline)
	}

	// Unsharded report fallback scope + missing cwd preserves entries and writes report.
	u := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 2, Col: 1, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusLived},
	}, "example.com/m", time.Second, 0, 0)
	up := filepath.Join(dir, "u.json")
	writeTestShardReport(t, up, u)
	getwdFunc = func() (string, error) { return "", errors.New("no wd") }
	singleOut := filepath.Join(dir, "single-merged.json")
	if err := run(context.Background(), []string{"merge", "-o", singleOut, "--baseline", basePath, up}); err != nil {
		t.Fatalf("unsharded baseline check without wd: %v", err)
	}
	if _, err := os.Stat(singleOut); err != nil {
		t.Fatalf("single report merge did not write output: %v", err)
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestRunMergeReportErrorsAndBaselineFailure(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	p1, p2 := makeTestShardReports(t, dir, &report.ShardScopeReport{InScopeFiles: []string{"a.go"}})

	// Missing report file -> exit 1 wrapping os.ErrNotExist.
	err := assertRunExitCode(t, []string{"merge", filepath.Join(dir, "missing.json")}, exitCodeRuntimeError)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing report error does not wrap os.ErrNotExist: %v", err)
	}

	// Missing shard -> MergeReports error (exit 1).
	assertRunExitCode(t, []string{"merge", "-o", filepath.Join(dir, "m.json"), p1}, exitCodeRuntimeError)

	// Malformed baseline -> exit 2 in both check and --baseline-update modes.
	badBase := filepath.Join(dir, "bad-base.json")
	mustWriteMergeFile(t, badBase, "{bad")
	assertRunExitCode(t, []string{"merge", "-o", filepath.Join(dir, "m.json"), "--baseline", badBase, p1, p2}, exitCodeUsageError)
	assertRunExitCode(t, []string{"merge", "-o", filepath.Join(dir, "m.json"), "--baseline", badBase, "--baseline-update", p1, p2}, exitCodeUsageError)

	// Baseline with no match for survivor -> exit 10 with action hints & recheck hint.
	emptyBase := filepath.Join(dir, "empty-base.json")
	if err := report.SaveBaseline(&report.Baseline{
		SchemaVersion: report.BaselineSchemaVersion,
		GoModule:      "example.com/m",
		Entries: []report.BaselineEntry{
			{ID: "deleted.go:G:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			{ID: "kept.go:H:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
		},
	}, emptyBase); err != nil {
		t.Fatal(err)
	}
	mustWriteMergeFile(t, filepath.Join(dir, "go.mod"), "module example.com/m\n\ngo 1.26.10\n")
	mustWriteMergeFile(t, filepath.Join(dir, "kept.go"), "package m\n")
	getwdFunc = func() (string, error) { return dir, nil }

	out.Reset()
	assertRunExitCode(t, []string{"merge", "-o", filepath.Join(dir, "m.json"), "--baseline", emptyBase, p1, p2}, exitCodeEfficacy)
	assertContains(t, out.String(), "New surviving mutants (1):")
	assertContains(t, out.String(), "Re-check a survivor:")

	// Unwritable JSON output path wraps *os.PathError.
	blocker := filepath.Join(dir, "blocker")
	mustWriteMergeFile(t, blocker, "x")
	err = assertRunExitCode(t, []string{"merge", "-o", filepath.Join(blocker, "out.json"), p1, p2}, exitCodeRuntimeError)
	assertWrappedPathError(t, err, "writing merged report")

	// Failing stdout during --annotations=github wraps writer error.
	brokenPipe := errors.New("broken pipe")
	stdout = errWriter{err: brokenPipe}
	err = assertRunExitCode(t, []string{"merge", "-q", "-o", filepath.Join(dir, "m.json"), "--annotations=github", p1, p2}, exitCodeRuntimeError)
	assertContains(t, err.Error(), "writing annotations")
	if !errors.Is(err, brokenPipe) {
		t.Errorf("annotation write error does not wrap writer error: %v", err)
	}
}

func TestRunMergeAuxOutputErrors(t *testing.T) {
	savePipelineSetupSeams(t)
	origSave := cacheSaveFunc
	t.Cleanup(func() { cacheSaveFunc = origSave })

	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	mustWriteMergeFile(t, blocker, "x")

	// Stryker merge error, Stryker write error, HTML write error.
	if err := run(context.Background(), []string{"merge", "--stryker-in", filepath.Join(dir, "missing-stryker.json"), "--stryker-output", filepath.Join(dir, "s.json")}); err == nil {
		t.Fatal("expected Stryker merge error")
	}
	validStryker := filepath.Join(dir, "st.json")
	mustWriteMergeFile(t, validStryker, `{"schemaVersion":"2","files":{}}`)

	err := run(context.Background(), []string{"merge", "--stryker-in", validStryker, "--stryker-output", filepath.Join(blocker, "s.json")})
	assertWrappedPathError(t, err, "writing merged Stryker report")

	err = run(context.Background(), []string{"merge", "--stryker-in", validStryker, "--html-output", filepath.Join(blocker, "r.html")})
	assertWrappedPathError(t, err, "writing merged HTML report")

	// Cache merge error and cache save error wrapping sentinel.
	if err := run(context.Background(), []string{"merge", "--cache-in", filepath.Join(dir, "missing-cache.json"), "--cache-out", filepath.Join(dir, "c.json")}); err == nil {
		t.Fatal("expected cache merge error")
	}
	validCache := filepath.Join(dir, "c.json")
	if err := cache.Save(&cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m"}, validCache); err != nil {
		t.Fatal(err)
	}
	diskFull := errors.New("disk full")
	cacheSaveFunc = func(*cache.Cache, string) error { return diskFull }
	err = run(context.Background(), []string{"merge", "--cache-in", validCache, "--cache-out", filepath.Join(dir, "out-c.json")})
	if err == nil || !errors.Is(err, diskFull) {
		t.Fatalf("cache save error = %v, want wrapped diskFull", err)
	}
	assertContains(t, err.Error(), "writing merged cache")
}

func TestLoadMergeBaseline(t *testing.T) {
	savePipelineSetupSeams(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	malformed := filepath.Join(dir, "bad.json")
	mustWriteMergeFile(t, malformed, "{bad")

	b, exists, err := loadMergeBaseline(missing, "example.com/m", true)
	if err != nil || exists || b != nil {
		t.Fatalf("missing allowMissing=true: got (%v, %v, %v), want (nil, false, nil)", b, exists, err)
	}

	b, exists, err = loadMergeBaseline(missing, "example.com/m", false)
	if err == nil || exists || b != nil {
		t.Fatalf("missing allowMissing=false: got (%v, %v, %v), want (nil, false, err)", b, exists, err)
	}
	assertContains(t, err.Error(), "run with --baseline-update to create it")

	for _, allowMissing := range []bool{false, true} {
		b, exists, err = loadMergeBaseline(malformed, "example.com/m", allowMissing)
		if err == nil || exists || b != nil {
			t.Fatalf("malformed allowMissing=%v: got (%v, %v, %v), want (nil, false, err)", allowMissing, b, exists, err)
		}
	}
}

func assertStringSet(t *testing.T, name string, got map[string]bool, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s = %v, want keys %v", name, got, want)
		return
	}
	for _, k := range want {
		if !got[k] {
			t.Errorf("%s = %v, missing key %q", name, got, k)
		}
	}
}

func TestMergeBaselineScope(t *testing.T) {
	inScope, enabled, excluded := mergeBaselineScope(&report.MergeResult{
		Scope: &report.ShardScopeReport{
			InScopeFiles:  []string{"a.go", "b.go"},
			ExcludedFiles: []string{"excl.go"},
			EnabledTypes:  []string{"ARITHMETIC_BASE"},
		},
	})
	assertStringSet(t, "inScope", inScope, "a.go", "b.go")
	assertStringSet(t, "excluded", excluded, "excl.go")
	assertStringSet(t, "enabledTypes", enabled, "ARITHMETIC_BASE")

	_, emptyEnabled, _ := mergeBaselineScope(&report.MergeResult{
		Scope: &report.ShardScopeReport{InScopeFiles: []string{"a.go"}},
	})
	if emptyEnabled != nil {
		t.Errorf("enabledTypes = %v, want nil when Scope.EnabledTypes is empty", emptyEnabled)
	}

	fbInScope, fbEnabled, fbExcluded := mergeBaselineScope(&report.MergeResult{
		Mutants: []mutator.Mutant{
			{StableID: "a.go:F:ARITHMETIC_BASE#1"},
			{StableID: "b.go:G:ARITHMETIC_BASE#1"},
			{StableID: "nocolon"},
			{StableID: ":emptyfile:ARITHMETIC_BASE#1"},
		},
	})
	assertStringSet(t, "fallback inScope", fbInScope, "a.go", "b.go")
	if fbEnabled != nil {
		t.Errorf("fallback enabledTypes = %v, want nil", fbEnabled)
	}
	if fbExcluded == nil || len(fbExcluded) != 0 {
		t.Errorf("fallback excluded = %#v, want empty non-nil map", fbExcluded)
	}
}

func TestMergeBaselineFileExists(t *testing.T) {
	savePipelineSetupSeams(t)

	// Valid go.mod directory used for both getwd-error and success cases.
	modDir := t.TempDir()
	mustWriteMergeFile(t, filepath.Join(modDir, "go.mod"), "module example.com/m\n\ngo 1.26.10\n")
	mustWriteMergeFile(t, filepath.Join(modDir, "kept.go"), "package m\n")
	mustWriteMergeFile(t, filepath.Join(modDir, "excl.go"), "package m\n")

	// getwd failure returns nil even when the returned path has a matching go.mod.
	getwdFunc = func() (string, error) { return modDir, errors.New("no wd") }
	if fn := mergeBaselineFileExists("example.com/m", nil); fn != nil {
		t.Fatal("expected nil when getwd fails")
	}

	// Missing go.mod with empty goModule -> nil.
	noModDir := t.TempDir()
	getwdFunc = func() (string, error) { return noModDir, nil }
	if fn := mergeBaselineFileExists("", nil); fn != nil {
		t.Fatal("expected nil when cwd has no go.mod")
	}

	getwdFunc = func() (string, error) { return modDir, nil }

	// Mismatched goModule -> nil.
	if fn := mergeBaselineFileExists("example.com/other", nil); fn != nil {
		t.Fatal("expected nil on mismatched goModule")
	}

	// Empty goModule with valid go.mod -> non-nil.
	if fn := mergeBaselineFileExists("", nil); fn == nil {
		t.Fatal("expected non-nil when goModule is empty and go.mod exists")
	}

	// Matching goModule checks disk existence and respects excluded map.
	fn := mergeBaselineFileExists("example.com/m", map[string]bool{"excl.go": true})
	if fn == nil {
		t.Fatal("expected non-nil for matching goModule")
	}
	if !fn("kept.go") {
		t.Error("expected kept.go to exist")
	}
	if fn("deleted.go") {
		t.Error("expected deleted.go not to exist")
	}
	if fn("excl.go") {
		t.Error("expected excl.go to be treated as non-existent because it is excluded")
	}
}
