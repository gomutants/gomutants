package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/report"
)

func TestRunMergeFlagValidation(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	// --help exits 0 (nil error).
	if err := run(context.Background(), []string{"merge", "--help"}); err != nil {
		t.Fatalf("merge --help: %v", err)
	}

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
		{"report-only flag without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "--threshold-efficacy=100"}, "require positional JSON report"},
		{"output without report paths", []string{"merge", "--cache-in=c1.json", "--cache-out=c.json", "-o=out.json"}, "require positional JSON report"},
		{"baseline-force without update", []string{"merge", "--baseline=b.json", "--baseline-force", "a.json"}, "--baseline-force requires --baseline-update"},
		{"baseline-update without baseline", []string{"merge", "--baseline-update", "a.json"}, "--baseline-update requires --baseline"},
		{"baseline-update with allow-incomplete", []string{"merge", "--baseline=b.json", "--baseline-update", "--allow-incomplete", "a.json"}, "cannot be used with --allow-incomplete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := run(context.Background(), tc.args)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if gotCode := exitCodeForError(err); gotCode != exitCodeUsageError {
				t.Errorf("exit code = %d, want %d (err=%v)", gotCode, exitCodeUsageError, err)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("err = %q, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func writeTestShardReport(t *testing.T, path string, r *report.Report) {
	t.Helper()
	if err := report.WriteJSON(r, path); err != nil {
		t.Fatal(err)
	}
}

func TestRunMergeFullFlowJSONStrykerHTMLCacheAndThresholds(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	srcA := filepath.Join(dir, "a.go")
	if err := os.WriteFile(srcA, []byte("package m\nfunc F(x int) int { return x + 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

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

	p1 := filepath.Join(dir, "shard-1.json")
	p2 := filepath.Join(dir, "shard-2.json")
	writeTestShardReport(t, p1, r1)
	writeTestShardReport(t, p2, r2)

	st1 := filepath.Join(dir, "stryker-1.json")
	st2 := filepath.Join(dir, "stryker-2.json")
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

	c1Path := filepath.Join(dir, "c1.json")
	c2Path := filepath.Join(dir, "c2.json")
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

	mergedOut := filepath.Join(dir, "merged.json")
	strykerOut := filepath.Join(dir, "merged-stryker.json")
	htmlOut := filepath.Join(dir, "merged.html")
	cacheOut := filepath.Join(dir, "merged-cache.json")

	// Efficacy is 50%, so --threshold-efficacy 80 exits 10 while still writing all outputs & annotations.
	err := run(context.Background(), []string{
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
	})
	if exitCodeForError(err) != exitCodeEfficacy {
		t.Fatalf("expected exit 10 on efficacy threshold, got err=%v (code=%d)", err, exitCodeForError(err))
	}
	if !strings.Contains(out.String(), "::warning file=a.go,line=2,col=34::") {
		t.Errorf("missing GitHub annotation in stdout:\n%s", out.String())
	}

	merged, err := report.ReadJSON(mergedOut)
	if err != nil {
		t.Fatalf("ReadJSON merged: %v", err)
	}
	if merged.MutantsTotal != 3 || merged.MutantsKilled != 1 || merged.MutantsLived != 1 || merged.MutantsNotCovered != 1 || merged.MutantsSuppressed != 1 {
		t.Fatalf("merged counts = %+v", merged)
	}
	if _, err := os.Stat(strykerOut); err != nil {
		t.Fatalf("merged Stryker missing: %v", err)
	}
	if _, err := os.Stat(htmlOut); err != nil {
		t.Fatalf("merged HTML missing: %v", err)
	}
	rawCache, err := os.ReadFile(cacheOut)
	if err != nil {
		t.Fatalf("merged cache missing: %v", err)
	}
	var mc cache.Cache
	if err := json.Unmarshal(rawCache, &mc); err != nil || len(mc.Entries) != 2 {
		t.Fatalf("merged cache entries=%d err=%v", len(mc.Entries), err)
	}

	// Threshold mcover gate (exit 11): 2/3 = 66.67% < 90%.
	out.Reset()
	err = run(context.Background(), []string{"merge", "-q", "-o", mergedOut, "--threshold-mcover=90", p1, p2})
	if exitCodeForError(err) != exitCodeMutantCoverage {
		t.Fatalf("expected exit 11 on mcover threshold, got err=%v (code=%d)", err, exitCodeForError(err))
	}

	// Standalone cache-only merge exits 0 without positional report files.
	if err := run(context.Background(), []string{"merge", "--cache-in", c1Path, "--cache-in", c2Path, "--cache-out", cacheOut}); err != nil {
		t.Fatalf("standalone cache merge: %v", err)
	}
}

func TestRunMergeBaselineCheckUpdateAndErrors(t *testing.T) {
	savePipelineSetupSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.26.10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "excl.go"), []byte("package m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	getwdFunc = func() (string, error) { return dir, nil }

	scope := &report.ShardScopeReport{
		InScopeFiles:  []string{"a.go"},
		ExcludedFiles: []string{"excl.go"},
		EnabledTypes:  []string{"ARITHMETIC_BASE"},
	}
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

	basePath := filepath.Join(dir, "baseline.json")
	mergedOut := filepath.Join(dir, "merged.json")

	// Missing baseline in check mode -> exit 2.
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, p1, p2}); exitCodeForError(err) != exitCodeUsageError {
		t.Fatalf("missing baseline: err=%v (code=%d), want exit 2", err, exitCodeForError(err))
	}

	// Bootstrap baseline via --baseline-update -> exit 0.
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, "--baseline-update", p1, p2}); err != nil {
		t.Fatalf("baseline bootstrap: %v", err)
	}
	loaded, err := report.LoadBaseline(basePath, "example.com/m")
	if err != nil || len(loaded.Entries) != 1 || loaded.Entries[0].ID != "a.go:F:ARITHMETIC_BASE#1" {
		t.Fatalf("bootstrapped baseline = %+v err=%v", loaded, err)
	}

	// Check mode against bootstrapped baseline -> exit 0, annotation skipped.
	out.Reset()
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, "--annotations=github", p1, p2}); err != nil {
		t.Fatalf("baseline check: %v", err)
	}
	if strings.Contains(out.String(), "::warning ") {
		t.Errorf("baselined survivor should not emit GitHub annotation:\n%s", out.String())
	}

	// Seed an excluded-file entry into the baseline; --baseline-update should prune it because excl.go is in ExcludedFiles.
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

	// PartialScope (e.g. --changed-since shards) refuses --baseline-update with exit 2.
	r1Partial := *r1
	r1Partial.ShardScope = &report.ShardScopeReport{InScopeFiles: []string{"a.go"}, PartialScope: true}
	r2Partial := *r2
	r2Partial.ShardScope = r1Partial.ShardScope
	pp1 := filepath.Join(dir, "sp1.json")
	pp2 := filepath.Join(dir, "sp2.json")
	writeTestShardReport(t, pp1, &r1Partial)
	writeTestShardReport(t, pp2, &r2Partial)
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, "--baseline-update", pp1, pp2}); exitCodeForError(err) != exitCodeUsageError {
		t.Fatalf("partial scope baseline-update: err=%v (code=%d), want exit 2", err, exitCodeForError(err))
	}

	// Unsharded report fallback scope + missing cwd go.mod (FileExists == nil) preserves entries.
	u := report.Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 2, Col: 1, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusLived},
	}, "example.com/m", time.Second, 0, 0)
	up := filepath.Join(dir, "u.json")
	writeTestShardReport(t, up, u)
	getwdFunc = func() (string, error) { return "", errors.New("no wd") }
	if err := run(context.Background(), []string{"merge", "-o", mergedOut, "--baseline", basePath, up}); err != nil {
		t.Fatalf("unsharded baseline check without wd: %v", err)
	}

	// Read error on missing report file -> exit 1.
	if err := run(context.Background(), []string{"merge", filepath.Join(dir, "missing.json")}); exitCodeForError(err) != exitCodeRuntimeError {
		t.Fatalf("missing report err=%v (code=%d), want exit 1", err, exitCodeForError(err))
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestRunMergeErrorPathsAndBaselineFailure(t *testing.T) {
	savePipelineSetupSeams(t)
	origSave := cacheSaveFunc
	t.Cleanup(func() { cacheSaveFunc = origSave })

	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	dir := t.TempDir()
	p1 := filepath.Join(dir, "s1.json")
	p2 := filepath.Join(dir, "s2.json")
	scope := &report.ShardScopeReport{InScopeFiles: []string{"a.go"}}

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
	writeTestShardReport(t, p1, r1)
	writeTestShardReport(t, p2, r2)

	// Missing shard -> MergeReports error (exit 1).
	if err := run(context.Background(), []string{"merge", "-o", filepath.Join(dir, "m.json"), p1}); exitCodeForError(err) != exitCodeRuntimeError {
		t.Fatalf("missing shard: err=%v code=%d", err, exitCodeForError(err))
	}

	// Malformed baseline file -> exit 2.
	badBase := filepath.Join(dir, "bad-base.json")
	_ = os.WriteFile(badBase, []byte("{bad"), 0o644)
	if err := run(context.Background(), []string{"merge", "-o", filepath.Join(dir, "m.json"), "--baseline", badBase, p1, p2}); exitCodeForError(err) != exitCodeUsageError {
		t.Fatalf("malformed baseline: err=%v code=%d", err, exitCodeForError(err))
	}

	// Empty baseline in check mode -> new survivor fails with exit 10 and prints BaselineNewSurvivors.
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
	// Put go.mod + kept.go in dir so mergeBaselineFileExists exercises both existing and missing files.
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.26.10\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "kept.go"), []byte("package m\n"), 0o644)
	getwdFunc = func() (string, error) { return dir, nil }

	out.Reset()
	err := run(context.Background(), []string{"merge", "-o", filepath.Join(dir, "m.json"), "--baseline", emptyBase, p1, p2})
	if exitCodeForError(err) != exitCodeEfficacy {
		t.Fatalf("new survivor baseline check: err=%v code=%d", err, exitCodeForError(err))
	}
	if !strings.Contains(out.String(), "New surviving mutants (1):") {
		t.Errorf("expected new survivor listing on stdout:\n%s", out.String())
	}

	// Mismatched go.mod in cwd -> mergeBaselineFileExists returns nil (preserves deleted.go).
	otherModDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(otherModDir, "go.mod"), []byte("module example.com/other\n"), 0o644)
	getwdFunc = func() (string, error) { return otherModDir, nil }
	if err := run(context.Background(), []string{"merge", "-o", filepath.Join(dir, "m.json"), "--baseline", emptyBase, p1, p2}); exitCodeForError(err) != exitCodeEfficacy {
		t.Fatalf("other module cwd check: err=%v", err)
	}

	// Unwritable JSON output path (parent is a regular file).
	blocker := filepath.Join(dir, "blocker")
	_ = os.WriteFile(blocker, []byte("x"), 0o644)
	if err := run(context.Background(), []string{"merge", "-o", filepath.Join(blocker, "out.json"), p1, p2}); exitCodeForError(err) != exitCodeRuntimeError {
		t.Fatalf("unwritable JSON output: err=%v", err)
	}

	// Failing stdout during --annotations=github.
	stdout = errWriter{err: errors.New("broken pipe")}
	if err := run(context.Background(), []string{"merge", "-q", "-o", filepath.Join(dir, "m.json"), "--annotations=github", p1, p2}); err == nil || !strings.Contains(err.Error(), "writing annotations") {
		t.Fatalf("annotation write failure: err=%v", err)
	}
	stdout = &out

	// Stryker merge error, Stryker write error, HTML write error.
	if err := run(context.Background(), []string{"merge", "--stryker-in", filepath.Join(dir, "missing-stryker.json"), "--stryker-output", filepath.Join(dir, "s.json")}); err == nil {
		t.Fatal("expected Stryker merge error")
	}
	validStryker := filepath.Join(dir, "st.json")
	_ = os.WriteFile(validStryker, []byte(`{"schemaVersion":"2","files":{}}`), 0o644)
	if err := run(context.Background(), []string{"merge", "--stryker-in", validStryker, "--stryker-output", filepath.Join(blocker, "s.json")}); err == nil || !strings.Contains(err.Error(), "writing merged Stryker report") {
		t.Fatalf("Stryker write error: err=%v", err)
	}
	if err := run(context.Background(), []string{"merge", "--stryker-in", validStryker, "--html-output", filepath.Join(blocker, "r.html")}); err == nil || !strings.Contains(err.Error(), "writing merged HTML report") {
		t.Fatalf("HTML write error: err=%v", err)
	}

	// Cache merge error and cache save error.
	if err := run(context.Background(), []string{"merge", "--cache-in", filepath.Join(dir, "missing-cache.json"), "--cache-out", filepath.Join(dir, "c.json")}); err == nil {
		t.Fatal("expected cache merge error")
	}
	validCache := filepath.Join(dir, "c.json")
	_ = cache.Save(&cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m"}, validCache)
	cacheSaveFunc = func(*cache.Cache, string) error { return errors.New("disk full") }
	if err := run(context.Background(), []string{"merge", "--cache-in", validCache, "--cache-out", filepath.Join(dir, "out-c.json")}); err == nil || !strings.Contains(err.Error(), "writing merged cache") {
		t.Fatalf("cache save error: err=%v", err)
	}
}
