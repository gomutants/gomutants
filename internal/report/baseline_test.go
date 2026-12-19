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
	if !strings.Contains(string(raw), `"original": "x > 0"`) {
		t.Errorf("saved baseline should not HTML-escape operators:\n%s", raw)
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

func entry(id, orig, repl string) BaselineEntry {
	return BaselineEntry{ID: id, Original: orig, Replacement: repl}
}

func testBaseline(mod string, entries ...BaselineEntry) *Baseline {
	return &Baseline{SchemaVersion: BaselineSchemaVersion, GoModule: mod, Entries: entries}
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
	b := testBaseline("example.com/mod",
		entry("malformed-id", "?", "!"),
		entry("z_other.go:H:BRANCH_IF#1", "y", "false"),
		entry("a_other.go:H:BRANCH_IF#1", "y", "false"),
		entry("deleted.go:Z:BRANCH_IF#1", "z", "true"),
		entry("a.go:Gone:BRANCH_IF#1", "x", "true"),
		entry("a.go:F:ARITHMETIC_BASE#2", "-", "+"),
		entry("a.go:F:ARITHMETIC_BASE#1", "+", "-"),
		entry("a.go:A:ARITHMETIC_BASE#1", "+", "-"),
	)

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
	// Under --changed-since / --run-mutant-id, untouched entries (both in-scope
	// and out-of-scope even if FileExists returns false) are Preserved, while an
	// entry explicitly tested and killed in this run is marked Resolved, and
	// Phase-2 churn fallback stays disabled.
	b := testBaseline("",
		entry("a.go:OldFunc:ARITHMETIC_BASE#1", "+", "-"),
		entry("a.go:Killed:ARITHMETIC_BASE#1", "*", "/"),
		entry("a.go:Keep:BRANCH_IF#1", "ok", "true"),
		entry("other.go:H:BRANCH_IF#1", "y", "false"),
	)
	mutants := []mutator.Mutant{
		makeMutant("a.go:Keep:BRANCH_IF#1", mutator.StatusLived, "ok", "true"),
		makeMutant("a.go:Killed:ARITHMETIC_BASE#1", mutator.StatusKilled, "*", "/"),
		makeMutant("a.go:NewFunc:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"a.go": true},
		PartialScope: true,
		FileExists:   func(string) bool { return false },
	})
	if len(diff.Matched) != 1 || len(diff.New) != 1 || len(diff.Resolved) != 1 || len(diff.Preserved) != 2 {
		t.Errorf("PartialScope diff = matched:%d new:%d resolved:%d preserved:%d, want 1/1/1/2",
			len(diff.Matched), len(diff.New), len(diff.Resolved), len(diff.Preserved))
	}
	if len(diff.Resolved) != 1 || diff.Resolved[0].ID != "a.go:Killed:ARITHMETIC_BASE#1" {
		t.Errorf("PartialScope Resolved = %+v, want [a.go:Killed:ARITHMETIC_BASE#1]", diff.Resolved)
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

func TestCompareBaselineEnabledTypesInfraNotCoveredAndSuppressed(t *testing.T) {
	b := testBaseline("example.com/mod",
		entry("a.go:DisabledType:BRANCH_IF#1", "ok", "true"),
		entry("a.go:EnabledGone:ARITHMETIC_BASE#1", "-", "+"),
		entry("a.go:InfraErr:ARITHMETIC_BASE#1", "*", "/"),
		entry("a.go:NotCov:ARITHMETIC_BASE#1", "%", "*"),
		entry("a.go:Suppressed:ARITHMETIC_BASE#1", "+", "-"),
		entry("a.go:SuppressedAnchor:ARITHMETIC_BASE#2", "%", "*"),
		entry("a.go:init:ARITHMETIC_BASE#1", "+", "-"),
	)
	mutants := []mutator.Mutant{
		makeMutant("a.go:InfraErr:ARITHMETIC_BASE#1", mutator.StatusInfraError, "*", "/"),
		makeMutant("a.go:NotCov:ARITHMETIC_BASE#1", mutator.StatusNotCovered, "%", "*"),
		// New survivors with matching tokens must NOT hijack InfraErr, NotCov,
		// Suppressed, SuppressedAnchor (rename), or suppressed init (repeated-decl-shift).
		makeMutant("a.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		makeMutant("a.go:NewB:ARITHMETIC_BASE#1", mutator.StatusLived, "*", "/"),
		makeMutant("a.go:NewC:ARITHMETIC_BASE#2", mutator.StatusLived, "%", "*"),
		makeMutant("a.go:NewD:ARITHMETIC_BASE#1", mutator.StatusLived, "%", "*"),
		makeMutant("a.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"a.go": true},
		EnabledTypes: map[string]bool{"ARITHMETIC_BASE": true},
		SuppressedIDs: []string{
			"a.go:Suppressed:ARITHMETIC_BASE#1",
			"a.go:SuppressedAnchor:ARITHMETIC_BASE#1",
			"a.go:init:ARITHMETIC_BASE#1",
		},
	})
	if len(diff.ChurnMatches) != 0 {
		t.Errorf("expected 0 churn matches, got %+v", diff.ChurnMatches)
	}
	assertMutantIDs(t, diff.New, []string{
		"a.go:NewA:ARITHMETIC_BASE#1",
		"a.go:NewB:ARITHMETIC_BASE#1",
		"a.go:NewC:ARITHMETIC_BASE#2",
		"a.go:NewD:ARITHMETIC_BASE#1",
		"a.go:init~2:ARITHMETIC_BASE#1",
	})
	assertEntryIDs(t, "Preserved", diff.Preserved, []string{
		"a.go:DisabledType:BRANCH_IF#1",
		"a.go:InfraErr:ARITHMETIC_BASE#1",
		"a.go:NotCov:ARITHMETIC_BASE#1",
	})
	assertEntryIDs(t, "Resolved", diff.Resolved, []string{
		"a.go:EnabledGone:ARITHMETIC_BASE#1",
		"a.go:Suppressed:ARITHMETIC_BASE#1",
		"a.go:SuppressedAnchor:ARITHMETIC_BASE#2",
		"a.go:init:ARITHMETIC_BASE#1",
	})
}

func assertEntryIDs(t *testing.T, label string, entries []BaselineEntry, want []string) {
	t.Helper()
	got := make([]string, len(entries))
	for i, e := range entries {
		got[i] = e.ID
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func TestCompareBaselineExactTokenMismatchPreventsTakeover(t *testing.T) {
	// Stored tokens must match for Phase-1 exact matching so a newly inserted
	// survivor cannot hijack an older entry's ID, while whitespace reformatting
	// and inner-block edits on block/clause removal mutators stay matched.
	b := testBaseline("example.com/mod",
		entry("a.go:Foo:ARITHMETIC_BASE#1", "+", "-"),       // original +->- killed at #2; new *->/ at #1 must NOT match
		entry("a.go:Bar:ARITHMETIC_BASE#1", "+", "-"),       // same Original, different Replacement must NOT match
		entry("a.go:Range:RANGE_BREAK#1", "", " break;"),    // single-empty-token entry matches exact tokens
		entry("a.go:RangeBad:RANGE_BREAK#1", "", " break;"), // single-empty-token entry rejects non-empty Original
		entry("a.go:Stmt:STATEMENT_REMOVE#1", "x = f(\n\ta,\n\tb,\n)", "_ = f(\n\ta,\n\tb,\n)"),
		entry("a.go:BrIf:BRANCH_IF#1", "{\n\toldLog()\n}", "{ _ = 0 }"),
		entry("a.go:BrElse:BRANCH_ELSE#1", "{\n\told()\n}", "{ _ = 0 }"),
		entry("a.go:BrCase:BRANCH_CASE#1", "old()", "_ = 0"),
		entry("a.go:Sel:SELECT_CASE_REMOVE#1", "case <-a:\n\told()", ""),
		entry("a.go:SelDef:SELECT_DEFAULT_REMOVE#1", "default:\n\told()", ""),
		entry("a.go:SelBad:SELECT_CASE_REMOVE#1", "case x:", ""),
		entry("a.go:Tokenless:ARITHMETIC_BASE#1", "", ""), // hand-crafted entry omitting both tokens matches any
	)
	mutants := []mutator.Mutant{
		makeMutant("a.go:Foo:ARITHMETIC_BASE#1", mutator.StatusLived, "*", "/"),
		makeMutant("a.go:Foo:ARITHMETIC_BASE#2", mutator.StatusKilled, "+", "-"),
		makeMutant("a.go:Bar:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "*"),
		makeMutant("a.go:Range:RANGE_BREAK#1", mutator.StatusLived, "", " break;"),
		makeMutant("a.go:RangeBad:RANGE_BREAK#1", mutator.StatusLived, "x", " break;"),
		makeMutant("a.go:Stmt:STATEMENT_REMOVE#1", mutator.StatusLived, "x = f( a, b, )", "_ = f( a, b, )"),
		makeMutant("a.go:BrIf:BRANCH_IF#1", mutator.StatusLived, "{\n\tnewLog()\n\tx()\n}", "{ _ = 0 }"),
		makeMutant("a.go:BrElse:BRANCH_ELSE#1", mutator.StatusLived, "{\n\tupdated()\n}", "{ _ = 0 }"),
		makeMutant("a.go:BrCase:BRANCH_CASE#1", mutator.StatusLived, "updated()", "_ = 0"),
		makeMutant("a.go:Sel:SELECT_CASE_REMOVE#1", mutator.StatusLived, "case <-a:\n\tupdated()", ""),
		makeMutant("a.go:SelDef:SELECT_DEFAULT_REMOVE#1", mutator.StatusLived, "default:\n\tupdated()", ""),
		makeMutant("a.go:SelBad:SELECT_CASE_REMOVE#1", mutator.StatusLived, "case x:", "other"),
		makeMutant("a.go:Tokenless:ARITHMETIC_BASE#1", mutator.StatusLived, "*", "/"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"a.go": true},
	})
	assertMutantIDs(t, diff.Matched, []string{
		"a.go:BrCase:BRANCH_CASE#1",
		"a.go:BrElse:BRANCH_ELSE#1",
		"a.go:BrIf:BRANCH_IF#1",
		"a.go:Range:RANGE_BREAK#1",
		"a.go:Sel:SELECT_CASE_REMOVE#1",
		"a.go:SelDef:SELECT_DEFAULT_REMOVE#1",
		"a.go:Stmt:STATEMENT_REMOVE#1",
		"a.go:Tokenless:ARITHMETIC_BASE#1",
	})
	assertMutantIDs(t, diff.New, []string{
		"a.go:Bar:ARITHMETIC_BASE#1",
		"a.go:Foo:ARITHMETIC_BASE#1",
		"a.go:RangeBad:RANGE_BREAK#1",
		"a.go:SelBad:SELECT_CASE_REMOVE#1",
	})
	if len(diff.ChurnMatches) != 0 {
		t.Errorf("token mismatches should not produce churn matches: %+v", diff.ChurnMatches)
	}
	if len(diff.Resolved) != 4 {
		t.Errorf("Resolved = %+v, want 4 unconsumed mismatched entries", diff.Resolved)
	}
}

func TestCompareBaselineChurnOrdinalShift(t *testing.T) {
	// Inserting a killed `a * b` (and a NOT_COVERED `%`) earlier in a function
	// shifts baselined `+` survivors from #1 to #2. Token verification on
	// non-LIVED mutants prevents the new #1 from falsely marking the old #1
	// resolved or preserved, allowing Phase-2 ordinal-shift detection.
	b := testBaseline("example.com/mod",
		entry("p.go:Foo:ARITHMETIC_BASE#1", "+", "-"),
		entry("p.go:Bar:ARITHMETIC_BASE#1", "+", "-"),
		entry("p.go:Ambig:ARITHMETIC_BASE#1", "+", "-"),
		entry("p.go:Ambig:ARITHMETIC_BASE#2", "+", "-"),
		entry("p.go:Same:ARITHMETIC_BASE#1", "+", "-"),
		entry("p.go:Same:ARITHMETIC_BASE#1", "*", "/"),
	)
	mutants := []mutator.Mutant{
		makeMutant("p.go:Foo:ARITHMETIC_BASE#1", mutator.StatusKilled, "*", "/"),
		makeMutant("p.go:Foo:ARITHMETIC_BASE#2", mutator.StatusLived, "+", "-"),
		makeMutant("p.go:Bar:ARITHMETIC_BASE#1", mutator.StatusNotCovered, "%", "*"),
		makeMutant("p.go:Bar:ARITHMETIC_BASE#2", mutator.StatusLived, "+", "-"),
		makeMutant("p.go:Ambig:ARITHMETIC_BASE#3", mutator.StatusLived, "+", "-"),
		makeMutant("p.go:Same:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	// Repeat to pin continue-vs-break across randomized map iteration order.
	for range 16 {
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		wantChurn := []BaselineChurnMatch{
			{OldID: "p.go:Bar:ARITHMETIC_BASE#1", NewID: "p.go:Bar:ARITHMETIC_BASE#2", Reason: "ordinal-shift"},
			{OldID: "p.go:Foo:ARITHMETIC_BASE#1", NewID: "p.go:Foo:ARITHMETIC_BASE#2", Reason: "ordinal-shift"},
		}
		if !slices.Equal(diff.ChurnMatches, wantChurn) {
			t.Fatalf("ChurnMatches = %+v, want %+v", diff.ChurnMatches, wantChurn)
		}
		assertMutantIDs(t, diff.New, []string{
			"p.go:Ambig:ARITHMETIC_BASE#3",
			"p.go:Bar:ARITHMETIC_BASE#2",
			"p.go:Foo:ARITHMETIC_BASE#2",
			"p.go:Same:ARITHMETIC_BASE#1",
		})
		assertNoneResolved(t, diff.Resolved, "p.go:Foo:ARITHMETIC_BASE#1", "p.go:Bar:ARITHMETIC_BASE#1")
		if diff.UnmatchedNewCount() != 2 || diff.BlockingNewCount() != 2 {
			t.Fatalf("UnmatchedNew=%d BlockingNew=%d, want 2/2", diff.UnmatchedNewCount(), diff.BlockingNewCount())
		}
	}
}

func TestCompareBaselineChurnInitShift(t *testing.T) {
	// Includes an unmatched orphan (to exercise continue vs break in loop) and
	// a shifted init survivor. Phase-2 churn stays in New (failing check mode)
	// while recording ChurnMatches so --baseline-update can refresh it.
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
	if len(diff.Matched) != 0 || diff.MatchedIDs["p.go:init~2:ARITHMETIC_BASE#1"] {
		t.Fatalf("churn match must not be auto-baselined in Matched: %+v", diff.Matched)
	}
	assertMutantIDs(t, diff.New, []string{"p.go:init~2:ARITHMETIC_BASE#1"})
	if diff.UnmatchedNewCount() != 0 {
		t.Errorf("UnmatchedNewCount() = %d, want 0", diff.UnmatchedNewCount())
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
	b := testBaseline("",
		entry("p.go::RETURN_ZERO#1", "v", "0"),
		entry("p.go:Existing:BRANCH_IF#1", "ok", "true"),
		entry("p.go:StillHere:BRANCH_IF#1", "a", "false"),
		entry("p.go:UnmatchedOld:RETURN_TRUE#1", "b", "true"),
		entry("p.go:oldHelper:CONDITIONALS_BOUNDARY#1", "<", "<="),
		entry("p.go:(T).Run:ARITHMETIC_BASE#1", "+", "-"),
	)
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
	assertMutantIDs(t, diff.Matched, []string{"p.go:Existing:BRANCH_IF#1"})
	assertMatchedIDs(t, diff, "p.go:Existing:BRANCH_IF#1")
	assertMutantIDs(t, diff.New, []string{
		"p.go:(*T).Run:ARITHMETIC_BASE#1",
		"p.go::RETURN_FALSE#1",
		"p.go:Existing:RETURN_TRUE#1",
		"p.go:newHelper:CONDITIONALS_BOUNDARY#1",
	})
	if diff.UnmatchedNewCount() != 2 {
		t.Errorf("UnmatchedNewCount() = %d, want 2", diff.UnmatchedNewCount())
	}
	assertNoneResolved(t, diff.Resolved, "p.go:oldHelper:CONDITIONALS_BOUNDARY#1", "p.go:(T).Run:ARITHMETIC_BASE#1")

	wantChurn := []BaselineChurnMatch{
		{OldID: "p.go:(T).Run:ARITHMETIC_BASE#1", NewID: "p.go:(*T).Run:ARITHMETIC_BASE#1", Reason: "function-renamed"},
		{OldID: "p.go:oldHelper:CONDITIONALS_BOUNDARY#1", NewID: "p.go:newHelper:CONDITIONALS_BOUNDARY#1", Reason: "function-renamed"},
	}
	if !slices.Equal(diff.ChurnMatches, wantChurn) {
		t.Errorf("ChurnMatches = %+v, want %+v", diff.ChurnMatches, wantChurn)
	}
}

func assertMatchedIDs(t *testing.T, diff *BaselineDiff, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if !diff.MatchedIDs[id] {
			t.Errorf("MatchedIDs missing %s", id)
		}
	}
}

func assertMutantIDs(t *testing.T, got []mutator.Mutant, want []string) {
	t.Helper()
	ids := make([]string, len(got))
	for i, m := range got {
		ids[i] = m.StableID
	}
	if !slices.Equal(ids, want) {
		t.Errorf("mutant IDs = %v, want %v", ids, want)
	}
}

func assertNoneResolved(t *testing.T, resolved []BaselineEntry, forbidden ...string) {
	t.Helper()
	for _, r := range resolved {
		if slices.Contains(forbidden, r.ID) {
			t.Errorf("matched orphan %s leaked into Resolved", r.ID)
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

func TestCompareBaselineChurnAmbiguousRenameFailsSafelyAsNew(t *testing.T) {
	cases := []struct {
		name      string
		entries   []BaselineEntry
		mutants   []mutator.Mutant
		wantChurn int
		wantNew   int
	}{
		{
			name: "two orphaned funcs with identical signature",
			entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldB:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			},
			mutants:   []mutator.Mutant{makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-")},
			wantChurn: 0,
			wantNew:   1,
		},
		{
			name:    "one orphan with two matching new funcs",
			entries: []BaselineEntry{{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"}},
			mutants: []mutator.Mutant{
				makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:NewB:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			},
			wantChurn: 0,
			wantNew:   2,
		},
		{
			name: "split function conflicts on old->new bijection while valid sibling still matches",
			entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldA:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
				{ID: "p.go:OldC:RETURN_ZERO#1", Original: "x", Replacement: "0"},
			},
			mutants: []mutator.Mutant{
				makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:NewB:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
				makeMutant("p.go:NewC:RETURN_ZERO#1", mutator.StatusLived, "x", "0"),
			},
			wantChurn: 1,
			wantNew:   3,
		},
		{
			name: "merged functions conflict on new->old bijection",
			entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldB:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
			},
			mutants: []mutator.Mutant{
				makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:NewA:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
			},
			wantChurn: 0,
			wantNew:   2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &Baseline{SchemaVersion: BaselineSchemaVersion, Entries: tc.entries}
			diff := CompareBaseline(b, tc.mutants, BaselineOptions{
				Path:         "b.json",
				InScopeFiles: map[string]bool{"p.go": true},
			})
			if len(diff.ChurnMatches) != tc.wantChurn || len(diff.New) != tc.wantNew {
				t.Errorf("got churn=%d new=%d, want %d/%d", len(diff.ChurnMatches), len(diff.New), tc.wantChurn, tc.wantNew)
			}
			if gotUnmatched := diff.UnmatchedNewCount(); gotUnmatched != tc.wantNew-tc.wantChurn {
				t.Errorf("UnmatchedNewCount() = %d, want %d", gotUnmatched, tc.wantNew-tc.wantChurn)
			}
		})
	}
}

func TestCompareBaselineChurnAmbiguousInitShiftFailsSafelyAsNew(t *testing.T) {
	cases := []struct {
		name      string
		entries   []BaselineEntry
		mutants   []mutator.Mutant
		wantChurn int
		wantNew   int
	}{
		{
			name: "two orphans and one survivor",
			entries: []BaselineEntry{
				entry("p.go:init:ARITHMETIC_BASE#1", "+", "-"),
				entry("p.go:init~2:ARITHMETIC_BASE#1", "+", "-"),
			},
			mutants:   []mutator.Mutant{makeMutant("p.go:init~3:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-")},
			wantChurn: 0,
			wantNew:   1,
		},
		{
			name:    "one orphan and two survivors",
			entries: []BaselineEntry{entry("p.go:init:ARITHMETIC_BASE#1", "+", "-")},
			mutants: []mutator.Mutant{
				makeMutant("p.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:init~3:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			},
			wantChurn: 0,
			wantNew:   2,
		},
		{
			name: "split init conflicts on old->new bijection",
			entries: []BaselineEntry{
				entry("p.go:init:ARITHMETIC_BASE#1", "+", "-"),
				entry("p.go:init:BRANCH_IF#1", "ok", "true"),
			},
			mutants: []mutator.Mutant{
				makeMutant("p.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:init~3:BRANCH_IF#1", mutator.StatusLived, "ok", "true"),
			},
			wantChurn: 0,
			wantNew:   2,
		},
		{
			name: "merged init conflicts on new->old bijection",
			entries: []BaselineEntry{
				entry("p.go:init:ARITHMETIC_BASE#1", "+", "-"),
				entry("p.go:init~2:BRANCH_IF#1", "ok", "true"),
			},
			mutants: []mutator.Mutant{
				makeMutant("p.go:init~3:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:init~3:BRANCH_IF#1", mutator.StatusLived, "ok", "true"),
			},
			wantChurn: 0,
			wantNew:   2,
		},
		{
			name: "same anchor never self-pairs while valid shift still matches",
			entries: []BaselineEntry{
				entry("p.go:Same:ARITHMETIC_BASE#1", "+", "-"),
				entry("p.go:Same:ARITHMETIC_BASE#1", "*", "/"),
				entry("p.go:init:BRANCH_IF#1", "ok", "true"),
			},
			mutants: []mutator.Mutant{
				makeMutant("p.go:Same:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
				makeMutant("p.go:init~2:BRANCH_IF#1", mutator.StatusLived, "ok", "true"),
			},
			wantChurn: 1,
			wantNew:   2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Repeat to pin continue-vs-break across randomized map iteration order.
			for range 16 {
				diff := CompareBaseline(testBaseline("", tc.entries...), tc.mutants, BaselineOptions{
					Path:         "b.json",
					InScopeFiles: map[string]bool{"p.go": true},
				})
				if len(diff.ChurnMatches) != tc.wantChurn || len(diff.New) != tc.wantNew {
					t.Fatalf("got churn=%d new=%d, want %d/%d", len(diff.ChurnMatches), len(diff.New), tc.wantChurn, tc.wantNew)
				}
				if tc.wantChurn > 0 && diff.ChurnMatches[0].Reason != "repeated-decl-shift" {
					t.Fatalf("churn reason = %q, want repeated-decl-shift", diff.ChurnMatches[0].Reason)
				}
			}
		})
	}
}

func TestBuildUpdatedBaselineAcceptNewFlag(t *testing.T) {
	if (*BaselineDiff)(nil).UnmatchedNewCount() != 0 || (*BaselineDiff)(nil).BlockingNewCount() != 0 {
		t.Error("nil BaselineDiff counts should be 0")
	}

	diff := &BaselineDiff{
		Matched: []mutator.Mutant{
			makeMutant("a.go:F:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("a.go:F:BRANCH_IF#1", mutator.StatusLived, "{\n\tx()\n}", "{ _ = 0 }"),
		},
		New: []mutator.Mutant{
			makeMutant("b.go:G:STATEMENT_REMOVE#1", mutator.StatusLived, "x = f(\n\ta,\n)", "_ = f(\n\ta,\n)"),
			makeMutant("d.go:NewName:ARITHMETIC_BASE#1", mutator.StatusLived, "*", "/"),
			makeMutant("e.go:init~2:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("f.go:Ord:ARITHMETIC_BASE#2", mutator.StatusLived, "-", "+"),
		},
		Preserved: []BaselineEntry{{ID: "c.go:H:RETURN_ZERO#1", Original: "x", Replacement: "0"}},
		ChurnMatches: []BaselineChurnMatch{
			{OldID: "d.go:OldName:ARITHMETIC_BASE#1", NewID: "d.go:NewName:ARITHMETIC_BASE#1", Reason: "function-renamed"},
			{OldID: "e.go:init:ARITHMETIC_BASE#1", NewID: "e.go:init~2:ARITHMETIC_BASE#1", Reason: "repeated-decl-shift"},
			{OldID: "f.go:Ord:ARITHMETIC_BASE#1", NewID: "f.go:Ord:ARITHMETIC_BASE#2", Reason: "ordinal-shift"},
		},
	}

	if got := diff.UnmatchedNewCount(); got != 1 {
		t.Errorf("UnmatchedNewCount() = %d, want 1", got)
	}
	if got := diff.BlockingNewCount(); got != 2 {
		t.Errorf("BlockingNewCount() = %d, want 2 (1 unmatched + 1 function-renamed)", got)
	}

	// Non-forced update retains Matched, Preserved, and auto-refreshable churn
	// (repeated-decl-shift, ordinal-shift), excluding genuinely new and function-renamed.
	ratchet := BuildUpdatedBaseline("example.com/mod", diff, false)
	assertEntryIDs(t, "ratchet", ratchet.Entries, []string{
		"a.go:F:ARITHMETIC_BASE#1",
		"a.go:F:BRANCH_IF#1",
		"c.go:H:RETURN_ZERO#1",
		"e.go:init~2:ARITHMETIC_BASE#1",
		"f.go:Ord:ARITHMETIC_BASE#2",
	})
	// Block-removal entries omit Original so inner edits never bloat the baseline.
	if ratchet.Entries[1].Original != "" || ratchet.Entries[1].Replacement != "{ _ = 0 }" {
		t.Errorf("BRANCH_IF entry = %+v, want empty Original and normalized Replacement", ratchet.Entries[1])
	}

	forced := BuildUpdatedBaseline("example.com/mod", diff, true)
	assertEntryIDs(t, "forced", forced.Entries, []string{
		"a.go:F:ARITHMETIC_BASE#1",
		"a.go:F:BRANCH_IF#1",
		"b.go:G:STATEMENT_REMOVE#1",
		"c.go:H:RETURN_ZERO#1",
		"d.go:NewName:ARITHMETIC_BASE#1",
		"e.go:init~2:ARITHMETIC_BASE#1",
		"f.go:Ord:ARITHMETIC_BASE#2",
	})
	if forced.Entries[2].Original != "x = f( a, )" || forced.Entries[2].Replacement != "_ = f( a, )" {
		t.Errorf("STATEMENT_REMOVE tokens not normalized: %+v", forced.Entries[2])
	}
}
