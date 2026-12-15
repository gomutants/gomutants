package report

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gomutants/gomutants/internal/mutator"
)

func TestParseStableID(t *testing.T) {
	// Pin cutLastByte boundaries directly (idx == -1, idx == 0, idx == 1).
	if b, a := cutLastByte("abc", ':'); b != "" || a != "" {
		t.Errorf("cutLastByte missing = (%q, %q), want empty", b, a)
	}
	if b, a := cutLastByte(":x", ':'); b != "" || a != "x" {
		t.Errorf("cutLastByte idx=0 = (%q, %q), want (\"\", \"x\")", b, a)
	}
	if b, a := cutLastByte("a:x", ':'); b != "a" || a != "x" {
		t.Errorf("cutLastByte idx=1 = (%q, %q), want (\"a\", \"x\")", b, a)
	}

	valid := []struct {
		id         string
		file       string
		anchor     string
		baseAnchor string
		typ        string
		ordinal    int
	}{
		{
			id:         "internal/cli/cli.go:parseArgs:CONDITIONALS_BOUNDARY#2",
			file:       "internal/cli/cli.go",
			anchor:     "parseArgs",
			baseAnchor: "parseArgs",
			typ:        "CONDITIONALS_BOUNDARY",
			ordinal:    2,
		},
		{
			id:         "a:F:ARITHMETIC_BASE#9",
			file:       "a",
			anchor:     "F",
			baseAnchor: "F",
			typ:        "ARITHMETIC_BASE",
			ordinal:    9,
		},
		{
			id:         "pkg/a.go:(*Runner).Run:ARITHMETIC_BASE#1",
			file:       "pkg/a.go",
			anchor:     "(*Runner).Run",
			baseAnchor: "(*Runner).Run",
			typ:        "ARITHMETIC_BASE",
			ordinal:    1,
		},
		{
			id:         "pkg/a.go::CONDITIONALS_BOUNDARY#1",
			file:       "pkg/a.go",
			anchor:     "",
			baseAnchor: "",
			typ:        "CONDITIONALS_BOUNDARY",
			ordinal:    1,
		},
		{
			id:         "pkg/a.go:init~2:ARITHMETIC_BASE#10",
			file:       "pkg/a.go",
			anchor:     "init~2",
			baseAnchor: "init",
			typ:        "ARITHMETIC_BASE",
			ordinal:    10,
		},
		{
			id:         "C:/repo/pkg/a.go:Fn:BRANCH_IF#3",
			file:       "C:/repo/pkg/a.go",
			anchor:     "Fn",
			baseAnchor: "Fn",
			typ:        "BRANCH_IF",
			ordinal:    3,
		},
	}
	for _, tc := range valid {
		p, ok := parseStableID(tc.id)
		if !ok {
			t.Fatalf("parseStableID(%q) = false, want true", tc.id)
		}
		if p.file != tc.file || p.anchor != tc.anchor || p.baseAnchor != tc.baseAnchor || p.typ != tc.typ || p.ordinal != tc.ordinal {
			t.Errorf("parseStableID(%q) = %+v, want {file:%q anchor:%q baseAnchor:%q typ:%q ordinal:%d}",
				tc.id, p, tc.file, tc.anchor, tc.baseAnchor, tc.typ, tc.ordinal)
		}
	}

	invalid := []string{
		"",
		"no-hash",
		"a.go:F:TYPE#",
		"a.go:F:TYPE#0",
		"a.go:F:TYPE#-1",
		"a.go:F:TYPE#01",
		"a.go:F:TYPE#abc",
		"a.go:F:TYPE#:1",
		"a.go:F:TYPE#1a",
		"a.go:F:#1",
		":F:TYPE#1",
		"a.go:TYPE#1",
		"a.go#1",
		"#1",
	}
	for _, id := range invalid {
		if p, ok := parseStableID(id); ok {
			t.Errorf("parseStableID(%q) = %+v, want false", id, p)
		}
	}
}

func TestSaveAndLoadBaselineRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", ".gomutants-baseline.json")

	in := &Baseline{
		GoModule: "example.com/mod",
		Entries: []BaselineEntry{
			{ID: "b.go:G:BRANCH_IF#1", Original: "x > 0", Replacement: "true"},
			{ID: "a.go:F:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			// Duplicate should be deduplicated on Save.
			{ID: "a.go:F:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
		},
	}
	if err := SaveBaseline(in, path); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Error("saved baseline should end with a trailing newline")
	}
	if runtime.GOOS != "windows" {
		refDir := filepath.Join(t.TempDir(), "ref")
		if err := os.Mkdir(refDir, 0o755); err != nil {
			t.Fatal(err)
		}
		refInfo, err := os.Stat(refDir)
		if err != nil {
			t.Fatal(err)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := dirInfo.Mode().Perm(), refInfo.Mode().Perm(); got != want {
			t.Errorf("parent dir mode = %04o, want %04o", got, want)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o644 {
			t.Errorf("baseline permissions = %04o, want 0644", perm)
		}
	}

	loaded, err := LoadBaseline(path, "example.com/mod")
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	if loaded.SchemaVersion != BaselineSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", loaded.SchemaVersion, BaselineSchemaVersion)
	}
	if loaded.GoModule != "example.com/mod" {
		t.Errorf("GoModule = %q, want example.com/mod", loaded.GoModule)
	}
	if len(loaded.Entries) != 2 {
		t.Fatalf("len(Entries) = %d, want 2", len(loaded.Entries))
	}
	if loaded.Entries[0].ID != "a.go:F:ARITHMETIC_BASE#1" || loaded.Entries[1].ID != "b.go:G:BRANCH_IF#1" {
		t.Errorf("entries not sorted deterministically: %+v", loaded.Entries)
	}
	if !BaselineEqual(in, loaded) {
		t.Error("BaselineEqual should be true after normalized round-trip")
	}
	// Empty caller goModule accepts any baseline module.
	if _, err := LoadBaseline(path, ""); err != nil {
		t.Errorf("LoadBaseline with empty goModule: %v", err)
	}
}

func TestSaveBaselineNilEmptyAndErrors(t *testing.T) {
	dir := t.TempDir()

	// nil baseline normalizes to schema_version=1 and empty entries array.
	nilPath := filepath.Join(dir, "nil.json")
	if err := SaveBaseline(nil, nilPath); err != nil {
		t.Fatalf("SaveBaseline(nil): %v", err)
	}
	data, err := os.ReadFile(nilPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"entries": []`) {
		t.Errorf("expected empty array in JSON, got:\n%s", data)
	}
	// Baseline with empty go_module loads under any module.
	if _, err := LoadBaseline(nilPath, "example.com/any"); err != nil {
		t.Errorf("LoadBaseline empty go_module: %v", err)
	}

	// BaselineEqual detects module and entry differences.
	a := &Baseline{GoModule: "example.com/a", Entries: []BaselineEntry{{ID: "a.go:F:T#1"}}}
	diffMod := &Baseline{GoModule: "example.com/b", Entries: []BaselineEntry{{ID: "a.go:F:T#1"}}}
	diffEntries := &Baseline{GoModule: "example.com/a", Entries: []BaselineEntry{{ID: "b.go:F:T#1"}}}
	if BaselineEqual(a, diffMod) {
		t.Error("BaselineEqual should be false when GoModule differs")
	}
	if BaselineEqual(a, diffEntries) {
		t.Error("BaselineEqual should be false when Entries differ")
	}

	// MkdirAll error: parent path is a regular file (must return the mkdir error
	// directly rather than falling through to CreateTemp).
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveBaseline(a, filepath.Join(blocker, "b.json")); err == nil || !strings.Contains(err.Error(), "mkdir") {
		t.Errorf("expected MkdirAll error when parent is a regular file, got %v", err)
	}

	// CreateTemp error: read-only directory.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		roDir := filepath.Join(dir, "readonly")
		if err := os.Mkdir(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		if err := SaveBaseline(a, filepath.Join(roDir, "b.json")); err == nil {
			t.Error("expected CreateTemp error in read-only directory")
		}
	}

	// commitBaselineTempFile write/chmod error cleans up temp file and leaves dst absent.
	tmp, err := os.CreateTemp(dir, ".gomutants-baseline-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	dst := filepath.Join(dir, "never-created.json")
	if err := commitBaselineTempFile(tmp, []byte("{}"), dst); err == nil {
		t.Error("expected error committing closed temp file")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("dst should not exist after error, got %v", err)
	}
	if _, err := os.Stat(tmpName); !os.IsNotExist(err) {
		t.Errorf("temp file should be removed after error, got %v", err)
	}
}

func TestLoadBaselineValidationErrors(t *testing.T) {
	dir := t.TempDir()

	// Missing file preserves os.ErrNotExist.
	_, err := LoadBaseline(filepath.Join(dir, "missing.json"), "example.com/mod")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file err = %v, want os.ErrNotExist", err)
	}

	// Corrupt JSON wraps *json.SyntaxError (%w).
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte(`{not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = LoadBaseline(corruptPath, "example.com/mod")
	var synErr *json.SyntaxError
	if !errors.As(err, &synErr) {
		t.Errorf("corrupt JSON err should wrap *json.SyntaxError, got %v", err)
	}

	cases := []struct {
		name    string
		content string
		module  string
		wantSub string
	}{
		{
			name:    "wrong schema version",
			content: `{"schema_version": 99, "go_module": "example.com/mod", "entries": []}`,
			module:  "example.com/mod",
			wantSub: "unsupported schema_version 99",
		},
		{
			name:    "missing schema version",
			content: `{"go_module": "example.com/mod", "entries": []}`,
			module:  "example.com/mod",
			wantSub: "unsupported schema_version 0",
		},
		{
			name:    "wrong module",
			content: `{"schema_version": 1, "go_module": "example.com/other", "entries": []}`,
			module:  "example.com/mod",
			wantSub: "belongs to module",
		},
		{
			name:    "invalid entry id",
			content: `{"schema_version": 1, "go_module": "example.com/mod", "entries": [{"id": "bad-id"}]}`,
			module:  "example.com/mod",
			wantSub: "invalid mutant id",
		},
		{
			name:    "duplicate entry id",
			content: `{"schema_version": 1, "go_module": "example.com/mod", "entries": [{"id": "a.go:F:T#1"}, {"id": "a.go:F:T#1"}]}`,
			module:  "example.com/mod",
			wantSub: "duplicate mutant id",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".json")
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadBaseline(p, tc.module)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("err = %q, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func makeMutant(id string, status mutator.MutantStatus, orig, repl string) mutator.Mutant {
	p, _ := parseStableID(id)
	return mutator.Mutant{
		StableID:    id,
		Type:        mutator.MutationType(p.typ),
		RelFile:     p.file,
		Original:    orig,
		Replacement: repl,
		Status:      status,
	}
}

func TestCompareBaselineExactNewResolvedPreservedAndSorted(t *testing.T) {
	// Nil BaselineDiff.ToReport returns nil.
	if (*BaselineDiff)(nil).ToReport() != nil {
		t.Error("(*BaselineDiff)(nil).ToReport() should be nil")
	}

	// Feed entries and mutants in reverse order to verify sortDiff sorts every slice.
	// Place malformed-id first so continue->break in classifyUnmatchedEntries drops
	// all subsequent entries, and allow FileExists("")==true so skipping !ok would
	// wrongly preserve it instead of resolving it.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		GoModule:      "example.com/mod",
		Entries: []BaselineEntry{
			{ID: "malformed-id", Original: "?", Replacement: "!"},                 // invalid ID -> resolved
			{ID: "z_other.go:H:BRANCH_IF#1", Original: "y", Replacement: "false"}, // out of scope, exists -> preserved
			{ID: "a_other.go:H:BRANCH_IF#1", Original: "y", Replacement: "false"}, // out of scope, exists -> preserved
			{ID: "deleted.go:Z:BRANCH_IF#1", Original: "z", Replacement: "true"},  // out of scope, deleted -> resolved
			{ID: "a.go:Gone:BRANCH_IF#1", Original: "x", Replacement: "true"},     // deleted func -> resolved
			{ID: "a.go:F:ARITHMETIC_BASE#2", Original: "-", Replacement: "+"},     // now KILLED -> resolved
			{ID: "a.go:F:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},     // still LIVED -> matched
			{ID: "a.go:A:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},     // still LIVED -> matched
		},
	}

	mutants := []mutator.Mutant{
		makeMutant("a.go:F:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		makeMutant("a.go:A:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		makeMutant("a.go:F:ARITHMETIC_BASE#2", mutator.StatusKilled, "-", "+"),
		makeMutant("a.go:Z:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="), // NEW survivor
		makeMutant("a.go:B:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, ">", ">="), // NEW survivor
		makeMutant("a.go:F:BRANCH_IF#1", mutator.StatusEquivalent, "ok", "true"),
		{StableID: "invalid-mutant-id", Status: mutator.StatusKilled},
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         ".gomutants-baseline.json",
		InScopeFiles: map[string]bool{"a.go": true},
		FileExists: func(rel string) bool {
			return rel != "deleted.go"
		},
	})

	if diff.Total != 8 {
		t.Errorf("Total = %d, want 8", diff.Total)
	}
	wantMatched := []string{"a.go:A:ARITHMETIC_BASE#1", "a.go:F:ARITHMETIC_BASE#1"}
	gotMatched := []string{diff.Matched[0].StableID, diff.Matched[1].StableID}
	if !slices.Equal(gotMatched, wantMatched) {
		t.Errorf("Matched = %v, want %v", gotMatched, wantMatched)
	}
	for _, id := range wantMatched {
		if !diff.MatchedIDs[id] {
			t.Errorf("MatchedIDs missing exact match %s", id)
		}
	}
	wantNew := []string{"a.go:B:CONDITIONALS_BOUNDARY#1", "a.go:Z:CONDITIONALS_BOUNDARY#1"}
	gotNew := []string{diff.New[0].StableID, diff.New[1].StableID}
	if !slices.Equal(gotNew, wantNew) {
		t.Errorf("New = %v, want %v", gotNew, wantNew)
	}
	wantResolved := []string{
		"a.go:F:ARITHMETIC_BASE#2",
		"a.go:Gone:BRANCH_IF#1",
		"deleted.go:Z:BRANCH_IF#1",
		"malformed-id",
	}
	gotResolved := make([]string, len(diff.Resolved))
	for i, r := range diff.Resolved {
		gotResolved[i] = r.ID
	}
	if !slices.Equal(gotResolved, wantResolved) {
		t.Errorf("Resolved = %v, want %v", gotResolved, wantResolved)
	}
	wantPreserved := []string{"a_other.go:H:BRANCH_IF#1", "z_other.go:H:BRANCH_IF#1"}
	gotPreserved := []string{diff.Preserved[0].ID, diff.Preserved[1].ID}
	if !slices.Equal(gotPreserved, wantPreserved) {
		t.Errorf("Preserved = %v, want %v", gotPreserved, wantPreserved)
	}

	rep := diff.ToReport()
	if rep.Path != ".gomutants-baseline.json" || rep.Total != 8 || rep.Matched != 2 || rep.New != 2 || rep.Resolved != 4 || rep.ChurnMatched != 0 {
		t.Errorf("ToReport() = %+v", rep)
	}
}

func TestCompareBaselinePartialScopeAndNilFileExists(t *testing.T) {
	// Under --changed-since, untouched entries (both in-scope and out-of-scope
	// even if FileExists returns false) are Preserved, never Resolved.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "a.go:OldFunc:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			{ID: "a.go:Keep:BRANCH_IF#1", Original: "ok", Replacement: "true"},
			{ID: "other.go:H:BRANCH_IF#1", Original: "y", Replacement: "false"},
		},
	}
	mutants := []mutator.Mutant{
		makeMutant("a.go:Keep:BRANCH_IF#1", mutator.StatusLived, "ok", "true"),
		makeMutant("a.go:NewFunc:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"a.go": true},
		PartialScope: true,
		FileExists:   func(string) bool { return false },
	})
	if len(diff.Matched) != 1 || len(diff.New) != 1 || len(diff.Resolved) != 0 || len(diff.Preserved) != 2 {
		t.Errorf("PartialScope diff = matched:%d new:%d resolved:%d preserved:%d, want 1/1/0/2",
			len(diff.Matched), len(diff.New), len(diff.Resolved), len(diff.Preserved))
	}

	// Nil FileExists preserves out-of-scope entries even in full-scope mode.
	diffNil := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"a.go": true},
	})
	if len(diffNil.Preserved) != 1 || diffNil.Preserved[0].ID != "other.go:H:BRANCH_IF#1" {
		t.Errorf("nil FileExists Preserved = %+v, want [other.go:H:BRANCH_IF#1]", diffNil.Preserved)
	}
}

func TestCompareBaselineChurnInitShift(t *testing.T) {
	// Includes an unmatched orphan (to exercise continue vs break in loop) and
	// a shifted init survivor.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "p.go:Unrelated:BRANCH_IF#1", Original: "x", Replacement: "true"},
			{ID: "p.go:init:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
		},
	}
	mutants := []mutator.Mutant{
		makeMutant("p.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"p.go": true},
	})
	if len(diff.New) != 0 {
		t.Fatalf("expected 0 new survivors, got %+v", diff.New)
	}
	if len(diff.Matched) != 1 || diff.Matched[0].StableID != "p.go:init~2:ARITHMETIC_BASE#1" {
		t.Fatalf("Matched = %+v", diff.Matched)
	}
	if !diff.MatchedIDs["p.go:init~2:ARITHMETIC_BASE#1"] {
		t.Error("MatchedIDs missing churn-matched init~2")
	}
	if len(diff.Resolved) != 1 || diff.Resolved[0].ID != "p.go:Unrelated:BRANCH_IF#1" {
		t.Errorf("Resolved = %+v, want only Unrelated (not matched init)", diff.Resolved)
	}
	if len(diff.ChurnMatches) != 1 {
		t.Fatalf("ChurnMatches = %+v, want 1", diff.ChurnMatches)
	}
	cm := diff.ChurnMatches[0]
	if cm.OldID != "p.go:init:ARITHMETIC_BASE#1" || cm.NewID != "p.go:init~2:ARITHMETIC_BASE#1" || cm.Reason != "repeated-decl-shift" {
		t.Errorf("ChurnMatch = %+v", cm)
	}

	updated := BuildUpdatedBaseline("example.com/mod", diff, false)
	if len(updated.Entries) != 1 || updated.Entries[0].ID != "p.go:init~2:ARITHMETIC_BASE#1" {
		t.Errorf("updated entries = %+v, want refreshed init~2", updated.Entries)
	}
}

func TestCompareBaselineChurnRenamedFunctionAndReceiver(t *testing.T) {
	// Include reverse-ordered renames, a skipped package-level entry (anchor==""),
	// a still-present anchor, a baseline-existing anchor, and an unmatched bucket
	// before the valid matches so continue->break and sortDiff(ChurnMatches) are pinned.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "p.go::RETURN_ZERO#1", Original: "v", Replacement: "0"},
			{ID: "p.go:Existing:BRANCH_IF#1", Original: "ok", Replacement: "true"},
			{ID: "p.go:StillHere:BRANCH_IF#1", Original: "a", Replacement: "false"},
			{ID: "p.go:UnmatchedOld:RETURN_TRUE#1", Original: "b", Replacement: "true"},
			{ID: "p.go:oldHelper:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
			{ID: "p.go:(T).Run:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
		},
	}
	mutants := []mutator.Mutant{
		makeMutant("p.go::RETURN_FALSE#1", mutator.StatusLived, "b", "false"),
		makeMutant("p.go:Existing:BRANCH_IF#1", mutator.StatusLived, "ok", "true"),
		makeMutant("p.go:Existing:RETURN_TRUE#1", mutator.StatusLived, "b", "true"), // must NOT match UnmatchedOld because Existing is already in baseline!
		makeMutant("p.go:StillHere:ARITHMETIC_BASE#2", mutator.StatusKilled, "*", "/"),
		makeMutant("p.go:newHelper:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
		makeMutant("p.go:(*T).Run:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"p.go": true},
	})
	if len(diff.Matched) != 3 {
		t.Fatalf("Matched = %+v, want 3 (Existing + 2 renamed)", diff.Matched)
	}
	for _, id := range []string{"p.go:(*T).Run:ARITHMETIC_BASE#1", "p.go:newHelper:CONDITIONALS_BOUNDARY#1"} {
		if !diff.MatchedIDs[id] {
			t.Errorf("MatchedIDs missing %s", id)
		}
	}
	// Package-level RETURN_FALSE#1 and Existing:RETURN_TRUE#1 must both remain New.
	wantNew := []string{"p.go::RETURN_FALSE#1", "p.go:Existing:RETURN_TRUE#1"}
	gotNew := make([]string, len(diff.New))
	for i, m := range diff.New {
		gotNew[i] = m.StableID
	}
	if !slices.Equal(gotNew, wantNew) {
		t.Errorf("New = %v, want %v", gotNew, wantNew)
	}
	// Matched renamed orphans must NOT appear in Resolved.
	for _, r := range diff.Resolved {
		if r.ID == "p.go:oldHelper:CONDITIONALS_BOUNDARY#1" || r.ID == "p.go:(T).Run:ARITHMETIC_BASE#1" {
			t.Errorf("matched orphan %s leaked into Resolved", r.ID)
		}
	}
	if len(diff.ChurnMatches) != 2 {
		t.Fatalf("ChurnMatches = %+v, want 2", diff.ChurnMatches)
	}
	if diff.ChurnMatches[0].NewID != "p.go:(*T).Run:ARITHMETIC_BASE#1" || diff.ChurnMatches[1].NewID != "p.go:newHelper:CONDITIONALS_BOUNDARY#1" {
		t.Errorf("ChurnMatches not sorted by NewID: %+v", diff.ChurnMatches)
	}
	for _, cm := range diff.ChurnMatches {
		if cm.Reason != "function-renamed" {
			t.Errorf("Reason = %q, want function-renamed", cm.Reason)
		}
	}
}

func TestCompareBaselineChurnNeverHijacksKilledOrStillPresentFunc(t *testing.T) {
	// 1. Killed init() ID (in allDiscoveredIDs) must NOT match a new init~2 survivor.
	// 2. Old function Beta still has another mutant -> must NOT be treated as renamed.
	// 3. Package-level orphan (anchor == "") in pkg_orphan.go (where no package-level
	//    mutant is discovered) must NOT match a function survivor.
	// 4. Package-level survivor (anchor == "") in pkg_surv.go (where no package-level
	//    entry existed in baseline) must NOT match a deleted function orphan.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "p.go:init:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			{ID: "p.go:Beta:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
			{ID: "pkg_orphan.go::RETURN_ZERO#1", Original: "1", Replacement: "0"},
			{ID: "pkg_surv.go:OldFn:RETURN_TRUE#1", Original: "x", Replacement: "true"},
		},
	}
	mutants := []mutator.Mutant{
		makeMutant("p.go:init:ARITHMETIC_BASE#1", mutator.StatusKilled, "+", "-"),
		makeMutant("p.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		makeMutant("p.go:Beta:BRANCH_IF#1", mutator.StatusKilled, "x", "true"),
		makeMutant("p.go:Delta:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
		makeMutant("pkg_orphan.go:NewFn:RETURN_ZERO#1", mutator.StatusLived, "1", "0"),
		makeMutant("pkg_surv.go::RETURN_TRUE#1", mutator.StatusLived, "x", "true"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"p.go": true, "pkg_orphan.go": true, "pkg_surv.go": true},
	})
	if len(diff.ChurnMatches) != 0 {
		t.Errorf("expected 0 churn matches, got %+v", diff.ChurnMatches)
	}
	if len(diff.New) != 4 {
		t.Errorf("expected 4 new survivors, got %+v", diff.New)
	}
	if len(diff.Resolved) != 4 {
		t.Errorf("expected 4 resolved entries, got %+v", diff.Resolved)
	}
}

func TestCompareBaselineChurnAmbiguousFailsSafelyAsNew(t *testing.T) {
	t.Run("two orphaned funcs with identical signature", func(t *testing.T) {
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldB:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 1 {
			t.Errorf("ambiguous orphans should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
		}
	})

	t.Run("one orphan with two matching new funcs", func(t *testing.T) {
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("p.go:NewB:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 2 {
			t.Errorf("ambiguous survivors should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
		}
	})

	t.Run("split function conflicts on old->new bijection while valid sibling still matches", func(t *testing.T) {
		// OldA splits into {NewA, NewB} (rejected); OldC -> NewC is a clean
		// bijection (must still match, killing continue->break in candidate loop).
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldA:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
				{ID: "p.go:OldC:RETURN_ZERO#1", Original: "x", Replacement: "0"},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("p.go:NewB:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
			makeMutant("p.go:NewC:RETURN_ZERO#1", mutator.StatusLived, "x", "0"),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 1 || diff.ChurnMatches[0].NewID != "p.go:NewC:RETURN_ZERO#1" || len(diff.New) != 2 {
			t.Errorf("split conflict: churn=%+v new=%+v, want 1 churn (NewC) and 2 new", diff.ChurnMatches, diff.New)
		}
	})

	t.Run("merged functions conflict on new->old bijection", func(t *testing.T) {
		// Two distinct old functions OldA and OldB both map into a single NewA ->
		// len(newToOld[NewA]) == 2 -> rejected as ambiguous!
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldB:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("p.go:NewA:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 2 {
			t.Errorf("merge conflict should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
		}
	})

	t.Run("ambiguous init shift with two orphans and one survivor", func(t *testing.T) {
		// len(oIdxs)==2 with len(sIdxs)==1 pins len(oIdxs) != 1 independently of len(sIdxs).
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:init:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:init~2:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:init~3:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 1 {
			t.Errorf("ambiguous init orphans should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
		}
	})

	t.Run("ambiguous init shift with one orphan and two survivors", func(t *testing.T) {
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:init:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("p.go:init~3:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 2 {
			t.Errorf("ambiguous init survivors should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
		}
	})
}

func TestBuildUpdatedBaselineAcceptNewFlag(t *testing.T) {
	diff := &BaselineDiff{
		Matched:   []mutator.Mutant{makeMutant("a.go:F:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-")},
		New:       []mutator.Mutant{makeMutant("b.go:G:BRANCH_IF#1", mutator.StatusLived, "ok", "true")},
		Preserved: []BaselineEntry{{ID: "c.go:H:RETURN_ZERO#1", Original: "x", Replacement: "0"}},
	}

	ratchet := BuildUpdatedBaseline("example.com/mod", diff, false)
	if len(ratchet.Entries) != 2 {
		t.Fatalf("ratchet len = %d, want 2: %+v", len(ratchet.Entries), ratchet.Entries)
	}
	if ratchet.Entries[0].ID != "a.go:F:ARITHMETIC_BASE#1" || ratchet.Entries[1].ID != "c.go:H:RETURN_ZERO#1" {
		t.Errorf("ratchet entries = %+v", ratchet.Entries)
	}

	forced := BuildUpdatedBaseline("example.com/mod", diff, true)
	if len(forced.Entries) != 3 {
		t.Fatalf("forced len = %d, want 3: %+v", len(forced.Entries), forced.Entries)
	}
	if forced.Entries[1].ID != "b.go:G:BRANCH_IF#1" {
		t.Errorf("forced entries = %+v", forced.Entries)
	}
}
