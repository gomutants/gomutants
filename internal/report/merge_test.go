package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/mutator"
)

func TestParseStatusAndReadJSON(t *testing.T) {
	statuses := []mutator.MutantStatus{
		mutator.StatusKilled,
		mutator.StatusLived,
		mutator.StatusNotCovered,
		mutator.StatusNotViable,
		mutator.StatusTimedOut,
		mutator.StatusEquivalent,
		mutator.StatusInfraError,
		mutator.StatusPending,
	}
	for _, s := range statuses {
		if got := ParseStatus(s.String()); got != s {
			t.Errorf("ParseStatus(%q) = %v, want %v", s.String(), got, s)
		}
	}
	if got := ParseStatus("UNKNOWN"); got != mutator.StatusPending {
		t.Errorf("ParseStatus(UNKNOWN) = %v, want PENDING", got)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	want := Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 3, Col: 5, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusKilled},
	}, "example.com/mod", 2*time.Second, 0, 0)
	if err := WriteJSON(want, path); err != nil {
		t.Fatal(err)
	}
	got, err := ReadJSON(path)
	if err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got.GoModule != "example.com/mod" || got.MutantsKilled != 1 {
		t.Fatalf("ReadJSON mismatch: %+v", got)
	}

	if _, err := ReadJSON(filepath.Join(dir, "missing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadJSON missing err = %v, want os.ErrNotExist", err)
	}
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	var synErr *json.SyntaxError
	if _, err := ReadJSON(badPath); !errors.As(err, &synErr) {
		t.Errorf("ReadJSON invalid JSON err = %v, want json.SyntaxError", err)
	}
}

func TestMergeReportsParityAndMetrics(t *testing.T) {
	scope := &ShardScopeReport{
		InScopeFiles:  []string{"a.go", "b.go"},
		ExcludedFiles: []string{"gen.go"},
		EnabledTypes:  []string{"ARITHMETIC_BASE", "BRANCH_IF"},
	}

	// Shard 1 owns first half of a.go; Shard 2 owns rest of a.go + b.go.
	s1 := Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 10, Col: 2, Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusKilled, FromCache: true},
		{StableID: "a.go:F:ARITHMETIC_BASE#2", RelFile: "a.go", Line: 10, Col: 2, Type: mutator.BranchIf, Original: "if", Replacement: "", Status: mutator.StatusLived},
		{StableID: "a.go:F:ARITHMETIC_BASE#3", RelFile: "a.go", Line: 12, Col: 1, Type: mutator.ArithmeticBase, Status: mutator.StatusNotCovered},
		{StableID: "a.go:F:ARITHMETIC_BASE#4", RelFile: "a.go", Line: 14, Col: 1, Type: mutator.ArithmeticBase, Status: mutator.StatusNotViable},
	}, "example.com/mod", 5*time.Second, 2, 1)
	s1.Files[0].Mutations[1].Baselined = true // should be cleared on merge
	s1.Shard = &ShardReport{Index: 1, Total: 2}
	s1.ShardScope = scope
	s1.SuppressedIDs = []string{"a.go:F:BRANCH_IF#9", "a.go:F:ARITHMETIC_BASE#9"}

	s2 := Generate([]mutator.Mutant{
		{StableID: "a.go:F:ARITHMETIC_BASE#0", RelFile: "a.go", Line: 5, Col: 3, Type: mutator.ArithmeticBase, Status: mutator.StatusTimedOut, FromCache: true},
		{StableID: "a.go:F:ARITHMETIC_BASE#5", RelFile: "a.go", Line: 5, Col: 1, Type: mutator.ArithmeticBase, Status: mutator.StatusEquivalent},
		{StableID: "b.go:G:ARITHMETIC_BASE#1", RelFile: "b.go", Line: 1, Col: 1, Type: mutator.ArithmeticBase, Status: mutator.StatusKilled, Rechecked: true},
		{StableID: "b.go:G:ARITHMETIC_BASE#2", RelFile: "b.go", Line: 2, Col: 1, Type: mutator.ArithmeticBase, Status: mutator.StatusInfraError},
	}, "example.com/mod", 12*time.Second, 1, 1)
	s2.Shard = &ShardReport{Index: 2, Total: 2}
	s2.ShardScope = scope
	s2.SuppressedIDs = []string{"b.go:G:ARITHMETIC_BASE#9", "a.go:F:ARITHMETIC_BASE#9"}

	// Pass shards out of order (s2 before s1) to verify deterministic sorting.
	res, err := MergeReports([]*Report{s2, s1}, MergeOptions{})
	if err != nil {
		t.Fatalf("MergeReports: %v", err)
	}
	r := res.Report
	if r.Shard != nil || r.ShardScope != nil || len(r.SuppressedIDs) != 0 || r.Baseline != nil {
		t.Fatalf("merged report should omit shard/baseline metadata: %+v", r)
	}
	if res.Scope == nil || !slices.Equal(res.Scope.InScopeFiles, scope.InScopeFiles) {
		t.Fatalf("res.Scope = %+v, want %+v", res.Scope, scope)
	}
	if r.GoModule != "example.com/mod" {
		t.Errorf("GoModule = %q", r.GoModule)
	}
	assertMergedParityMetrics(t, r)
	assertMergedParityFiles(t, r)
	if !slices.Equal(res.ShardIndices, []int{1, 2}) || res.ShardTotal != 2 || res.Incomplete {
		t.Errorf("shard meta = indices=%v total=%d incomplete=%v", res.ShardIndices, res.ShardTotal, res.Incomplete)
	}
	wantSupp := []string{"a.go:F:ARITHMETIC_BASE#9", "a.go:F:BRANCH_IF#9", "b.go:G:ARITHMETIC_BASE#9"}
	if !slices.Equal(res.SuppressedIDs, wantSupp) {
		t.Errorf("SuppressedIDs = %v, want %v", res.SuppressedIDs, wantSupp)
	}
	if len(res.Mutants) != 8 {
		t.Errorf("len(res.Mutants) = %d, want 8", len(res.Mutants))
	}
}

func assertMergedParityMetrics(t *testing.T, r *Report) {
	t.Helper()
	if r.MutantsTotal != 8 || r.MutantsKilled != 2 || r.MutantsLived != 1 ||
		r.MutantsNotCovered != 1 || r.MutantsNotViable != 1 || r.MutantsTimedOut != 1 ||
		r.MutantsEquivalent != 1 || r.MutantsInfraError != 1 {
		t.Fatalf("unexpected counts: %+v", r)
	}
	if r.MutantsCached != 2 || r.MutantsRechecked != 1 || r.MutantsRecheckKilled != 1 {
		t.Errorf("unexpected cache/recheck counts: cached=%d rechecked=%d recheckKilled=%d",
			r.MutantsCached, r.MutantsRechecked, r.MutantsRecheckKilled)
	}
	if r.MutantsSuppressed != 3 || r.MutantsSuppressedByCalls != 2 {
		t.Errorf("suppressed = %d (calls=%d), want 3 (2)", r.MutantsSuppressed, r.MutantsSuppressedByCalls)
	}
	if r.ElapsedTime != 12 {
		t.Errorf("ElapsedTime = %v, want 12 (max)", r.ElapsedTime)
	}
	// Efficacy: 2 / (2+1) = 66.666...%
	wantEff := pct(2, 3)
	wantCov := pct(7, 8)
	if r.TestEfficacy != wantEff || r.MutationsCoverage != wantCov {
		t.Errorf("efficacy=%v (want %v), coverage=%v (want %v)", r.TestEfficacy, wantEff, r.MutationsCoverage, wantCov)
	}
	if r.MutatorStatistics["arithmetic_base"] != 6 || r.MutatorStatistics["branch_if"] != 1 {
		t.Errorf("MutatorStatistics = %+v", r.MutatorStatistics)
	}
}

func assertMergedParityFiles(t *testing.T, r *Report) {
	t.Helper()
	if len(r.Files) != 2 || r.Files[0].FileName != "a.go" || r.Files[1].FileName != "b.go" {
		t.Fatalf("Files order mismatch: %+v", r.Files)
	}
	// Verify within a.go sorting: line 5 col 1 -> line 5 col 3 -> line 10 col 2 ARITHMETIC_BASE -> line 10 col 2 BRANCH_IF -> line 12 -> line 14.
	aMuts := r.Files[0].Mutations
	wantOrder := []string{
		"a.go:F:ARITHMETIC_BASE#5",
		"a.go:F:ARITHMETIC_BASE#0",
		"a.go:F:ARITHMETIC_BASE#1",
		"a.go:F:ARITHMETIC_BASE#2",
		"a.go:F:ARITHMETIC_BASE#3",
		"a.go:F:ARITHMETIC_BASE#4",
	}
	for i, wantID := range wantOrder {
		if aMuts[i].ID != wantID {
			t.Errorf("a.go mutation[%d] = %q, want %q", i, aMuts[i].ID, wantID)
		}
		if aMuts[i].Baselined {
			t.Errorf("a.go mutation[%d] still has Baselined=true", i)
		}
	}
}

func TestMergeReportsUnshardedAndIncomplete(t *testing.T) {
	// Unsharded manual package reports: empty GoModule both before and after non-empty,
	// plus 5 files to ensure Files sorting is strictly enforced regardless of map iteration order.
	u1 := &Report{
		GoModule: "",
		Files: []FileReport{
			{FileName: "z.go", Mutations: []MutationReport{{ID: "z#1", Type: "BRANCH_IF", Status: "KILLED", Line: 1, Column: 1}}},
			{FileName: "a.go", Mutations: []MutationReport{
				{ID: "a.go:F:BRANCH_IF#2", Type: "BRANCH_IF", Status: "KILLED", Line: 1, Column: 1},
				{ID: "a.go:F:BRANCH_IF#1", Type: "BRANCH_IF", Status: "KILLED", Line: 1, Column: 1},
			}},
		},
		ElapsedTime: 3,
	}
	u2 := &Report{
		GoModule: "example.com/mod",
		Files: []FileReport{
			{FileName: "m.go", Mutations: []MutationReport{{ID: "", Type: "BRANCH_IF", Status: "LIVED", Line: 2, Column: 1}}},
			{FileName: "b.go", Mutations: []MutationReport{{ID: "b#1", Type: "BRANCH_IF", Status: "KILLED", Line: 1, Column: 1}}},
		},
		ElapsedTime: 1,
	}
	u3 := &Report{
		GoModule: "",
		Files: []FileReport{
			{FileName: "c.go", Mutations: []MutationReport{{ID: "c#1", Type: "BRANCH_IF", Status: "KILLED", Line: 1, Column: 1}}},
		},
	}
	res, err := MergeReports([]*Report{u1, u2, u3}, MergeOptions{})
	if err != nil {
		t.Fatalf("unsharded merge: %v", err)
	}
	if res.ShardTotal != 0 || res.Incomplete || res.Report.GoModule != "example.com/mod" || res.Report.ElapsedTime != 3 {
		t.Fatalf("unexpected unsharded result: %+v", res)
	}
	wantNames := []string{"a.go", "b.go", "c.go", "m.go", "z.go"}
	gotNames := make([]string, len(res.Report.Files))
	for i, f := range res.Report.Files {
		gotNames[i] = f.FileName
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("file order = %v, want %v", gotNames, wantNames)
	}
	if res.Report.Files[0].Mutations[0].ID != "a.go:F:BRANCH_IF#1" {
		t.Errorf("ID tiebreak failed: %+v", res.Report.Files[0].Mutations)
	}

	// Single shard 1/1 is valid and complete (tests boundary Total==1, Index==1).
	only := &Report{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 1}}
	onlyRes, err := MergeReports([]*Report{only}, MergeOptions{})
	if err != nil || onlyRes.Incomplete || onlyRes.ShardTotal != 1 {
		t.Fatalf("1/1 shard merge: res=%+v err=%v", onlyRes, err)
	}

	// Missing first shard (1) and missing last shard (2) both detected.
	s1of2 := &Report{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}}
	s2of2 := &Report{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}}
	if _, err := MergeReports([]*Report{s2of2}, MergeOptions{}); err == nil || !strings.Contains(err.Error(), "[1]") {
		t.Fatalf("expected missing shard [1], got %v", err)
	}
	if _, err := MergeReports([]*Report{s1of2}, MergeOptions{}); err == nil || !strings.Contains(err.Error(), "[2]") {
		t.Fatalf("expected missing shard [2], got %v", err)
	}

	// Incomplete shards allowed when AllowIncomplete is true.
	s1 := &Report{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 3}}
	s3 := &Report{GoModule: "m", Shard: &ShardReport{Index: 3, Total: 3}}
	if _, err := MergeReports([]*Report{s1, s3}, MergeOptions{}); err == nil || !strings.Contains(err.Error(), "missing shard") {
		t.Fatalf("expected missing shard error, got %v", err)
	}
	inc, err := MergeReports([]*Report{s1, s3}, MergeOptions{AllowIncomplete: true})
	if err != nil {
		t.Fatalf("AllowIncomplete merge failed: %v", err)
	}
	if !inc.Incomplete || !slices.Equal(inc.ShardIndices, []int{1, 3}) {
		t.Fatalf("unexpected incomplete result: %+v", inc)
	}
}

func TestMergeReportsErrors(t *testing.T) {
	cases := []struct {
		name    string
		reports []*Report
		wantSub string
	}{
		{"empty", nil, "no reports"},
		{
			"different modules",
			[]*Report{{GoModule: "m1"}, {GoModule: "m2"}},
			"different modules",
		},
		{
			"mixed sharded and unsharded",
			[]*Report{{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}}, {GoModule: "m"}},
			"1 sharded, 1 unsharded",
		},
		{
			"invalid shard total zero",
			[]*Report{{GoModule: "m", Shard: &ShardReport{Index: 0, Total: 0}}},
			"invalid shard metadata",
		},
		{
			"invalid shard index zero",
			[]*Report{{GoModule: "m", Shard: &ShardReport{Index: 0, Total: 2}}},
			"invalid shard metadata",
		},
		{
			"invalid shard bounds",
			[]*Report{{GoModule: "m", Shard: &ShardReport{Index: 3, Total: 2}}},
			"invalid shard metadata",
		},
		{
			"mismatched total",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 3}},
			},
			"mismatched shard total",
		},
		{
			"duplicate shard index",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}},
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}},
			},
			"duplicate shard index",
		},
		{
			"mismatched scope non-nil vs nil",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}},
			},
			"between shard 1/2 and shard 2/2",
		},
		{
			"mismatched scope nil vs non-nil",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}}},
			},
			"mismatched shard scope",
		},
		{
			"mismatched scope partial",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}, PartialScope: true}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}, PartialScope: false}},
			},
			"mismatched shard scope",
		},
		{
			"mismatched scope in-scope files",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"b.go"}}},
			},
			"mismatched shard scope",
		},
		{
			"mismatched scope excluded files",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}, ExcludedFiles: []string{"x.go"}}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}, ExcludedFiles: []string{"y.go"}}},
			},
			"mismatched shard scope",
		},
		{
			"mismatched scope enabled types",
			[]*Report{
				{GoModule: "m", Shard: &ShardReport{Index: 1, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}, EnabledTypes: []string{"A"}}},
				{GoModule: "m", Shard: &ShardReport{Index: 2, Total: 2}, ShardScope: &ShardScopeReport{InScopeFiles: []string{"a.go"}, EnabledTypes: []string{"B"}}},
			},
			"mismatched shard scope",
		},
		{
			"duplicate mutant id",
			[]*Report{
				{GoModule: "m", Files: []FileReport{{FileName: "a.go", Mutations: []MutationReport{{ID: "dup#1"}}}}},
				{GoModule: "m", Files: []FileReport{{FileName: "a.go", Mutations: []MutationReport{{ID: "dup#1"}}}}},
			},
			"duplicate mutant id",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := MergeReports(tc.reports, MergeOptions{})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func TestMergeStrykerAndHTML(t *testing.T) {
	dir := t.TempDir()
	srcA := "package a\nfunc f(x int) int { return x + 1 }\n"
	srcB := "package b\nfunc g(x int) int { return x - 1 }\n"
	fileA := filepath.Join(dir, "a.go")
	fileB := filepath.Join(dir, "b.go")
	if err := os.WriteFile(fileA, []byte(srcA), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte(srcB), 0o644); err != nil {
		t.Fatal(err)
	}

	s1Path := filepath.Join(dir, "stryker-1.json")
	s2Path := filepath.Join(dir, "stryker-2.json")
	_ = os.WriteFile(s1Path, []byte(`{"schemaVersion":"2","thresholds":{"high":85,"low":65},"projectRoot":"`+dir+`","files":{"a.go":{"language":"go","source":"`+strings.ReplaceAll(srcA, "\n", `\n`)+`","mutants":[{"id":"a.go:f:ARITHMETIC_BASE#2","mutatorName":"ARITHMETIC_BASE","location":{"start":{"line":2,"column":32},"end":{"line":2,"column":33}},"status":"Killed","replacement":"-"}]},"c.go":{"language":"go","source":"package c\n","mutants":[{"id":"","mutatorName":"X","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}},"status":"Killed"}]}}}`), 0o644)
	_ = os.WriteFile(s2Path, []byte(`{"schemaVersion":"2","thresholds":{"high":90,"low":70},"projectRoot":"/other","files":{"a.go":{"language":"go","source":"`+strings.ReplaceAll(srcA, "\n", `\n`)+`","mutants":[{"id":"a.go:f:ARITHMETIC_BASE#1","mutatorName":"ARITHMETIC_BASE","location":{"start":{"line":2,"column":30},"end":{"line":2,"column":31}},"status":"Survived","replacement":"0"}]},"b.go":{"language":"go","source":"`+strings.ReplaceAll(srcB, "\n", `\n`)+`","mutants":[{"id":"b.go:g:ARITHMETIC_BASE#1","mutatorName":"ARITHMETIC_BASE","location":{"start":{"line":2,"column":32},"end":{"line":2,"column":33}},"status":"Killed","replacement":"+"},{"id":"","mutatorName":"Y","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}},"status":"Killed"}]}}}`), 0o644)

	mergedBytes, err := MergeStryker([]string{s1Path, s2Path}, "1.2.3")
	if err != nil {
		t.Fatalf("MergeStryker: %v", err)
	}
	var got strykerReport
	if err := json.Unmarshal(mergedBytes, &got); err != nil {
		t.Fatal(err)
	}
	if got.SchemaVersion != "2" || got.ProjectRoot != dir || got.Thresholds != (strykerThresholds{High: 85, Low: 65}) || got.Framework.Version != "1.2.3" {
		t.Fatalf("unexpected header: %+v", got)
	}
	if len(got.Files) != 3 || len(got.Files["a.go"].Mutants) != 2 || len(got.Files["b.go"].Mutants) != 2 || len(got.Files["c.go"].Mutants) != 1 {
		t.Fatalf("unexpected merged files: %+v", got.Files)
	}
	if got.Files["a.go"].Mutants[0].ID != "a.go:f:ARITHMETIC_BASE#1" {
		t.Errorf("a.go mutants not sorted: %+v", got.Files["a.go"].Mutants)
	}

	// Verify HTML output works seamlessly from merged Stryker bytes.
	htmlPath := filepath.Join(dir, "merged.html")
	if err := WriteHTMLBytes(htmlPath, mergedBytes); err != nil {
		t.Fatalf("WriteHTMLBytes: %v", err)
	}
	htmlData, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(htmlData), "a.go:f:ARITHMETIC_BASE#1") || !strings.Contains(string(htmlData), "b.go:g:ARITHMETIC_BASE#1") {
		t.Error("merged HTML missing expected mutant IDs")
	}
}

func TestMergeStrykerErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := MergeStryker(nil, "1.0"); err == nil {
		t.Error("expected error on empty paths")
	}
	if _, err := MergeStryker([]string{filepath.Join(dir, "missing.json")}, "1.0"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected wrapped os.ErrNotExist on missing file, got %v", err)
	}

	badJSON := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badJSON, []byte("{"), 0o644)
	var synErr *json.SyntaxError
	if _, err := MergeStryker([]string{badJSON}, "1.0"); !errors.As(err, &synErr) {
		t.Errorf("expected wrapped json.SyntaxError on invalid JSON, got %v", err)
	}

	badSchema := filepath.Join(dir, "v1.json")
	_ = os.WriteFile(badSchema, []byte(`{"schemaVersion":"1","files":{}}`), 0o644)
	if _, err := MergeStryker([]string{badSchema}, "1.0"); err == nil || !strings.Contains(err.Error(), "schemaVersion") {
		t.Errorf("expected schemaVersion error, got %v", err)
	}

	s1 := filepath.Join(dir, "s1.json")
	s2Dup := filepath.Join(dir, "s2dup.json")
	s2Diff := filepath.Join(dir, "s2diff.json")
	s2Lang := filepath.Join(dir, "s2lang.json")
	_ = os.WriteFile(s1, []byte(`{"schemaVersion":"2","files":{"a.go":{"language":"go","source":"pkg a","mutants":[{"id":"id1","mutatorName":"X","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}},"status":"Killed"}]}}}`), 0o644)
	_ = os.WriteFile(s2Dup, []byte(`{"schemaVersion":"2","files":{"a.go":{"language":"go","source":"pkg a","mutants":[{"id":"id1","mutatorName":"X","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}},"status":"Killed"}]}}}`), 0o644)
	_ = os.WriteFile(s2Diff, []byte(`{"schemaVersion":"2","files":{"a.go":{"language":"go","source":"DIFFERENT","mutants":[{"id":"id2","mutatorName":"X","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}},"status":"Killed"}]}}}`), 0o644)
	_ = os.WriteFile(s2Lang, []byte(`{"schemaVersion":"2","files":{"a.go":{"language":"rust","source":"pkg a","mutants":[{"id":"id2","mutatorName":"X","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}},"status":"Killed"}]}}}`), 0o644)

	if _, err := MergeStryker([]string{s1, s2Dup}, "1.0"); err == nil || !strings.Contains(err.Error(), "duplicate mutant id") {
		t.Errorf("expected duplicate mutant id error, got %v", err)
	}
	if _, err := MergeStryker([]string{s1, s2Diff}, "1.0"); err == nil || !strings.Contains(err.Error(), "differs from another shard") {
		t.Errorf("expected source mismatch error, got %v", err)
	}
	if _, err := MergeStryker([]string{s1, s2Lang}, "1.0"); err == nil || !strings.Contains(err.Error(), "differs from another shard") {
		t.Errorf("expected language mismatch error, got %v", err)
	}
}

func TestTerminalShardAndMergeHeaders(t *testing.T) {
	var buf bytes.Buffer
	term := NewTerminal(&buf, 0, false, false)
	term.ShardHeader("1.0.0", "[./...]", "2/4", 4, 34)
	if !strings.Contains(buf.String(), "Target: [./...] (shard 2/4)") {
		t.Errorf("ShardHeader output = %q", buf.String())
	}

	buf.Reset()
	term.MergeHeader("1.0.0", 4, 4)
	if !strings.Contains(buf.String(), "gomutants v1.0.0 (merge)") || !strings.Contains(buf.String(), "4 reports (4 of 4 shards)") {
		t.Errorf("MergeHeader sharded output = %q", buf.String())
	}

	buf.Reset()
	term.MergeHeader("1.0.0", 1, 1)
	if !strings.Contains(buf.String(), "1 reports (1 of 1 shards)") {
		t.Errorf("MergeHeader single-shard output = %q", buf.String())
	}

	buf.Reset()
	term.MergeHeader("1.0.0", 2, 0)
	if !strings.Contains(buf.String(), "Inputs: 2 reports\n") {
		t.Errorf("MergeHeader unsharded output = %q", buf.String())
	}

	buf.Reset()
	quiet := NewTerminal(&buf, 0, false, true)
	quiet.ShardHeader("1.0.0", "[./...]", "1/2", 2, 10)
	quiet.MergeHeader("1.0.0", 2, 2)
	if buf.Len() != 0 {
		t.Errorf("quiet headers wrote %q", buf.String())
	}
}
