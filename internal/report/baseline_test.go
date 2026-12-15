package report

import (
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
		"a.go:F:#1",
		":F:TYPE#1",
		"a.go:TYPE#1",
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
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm&0o444 != 0o444 {
			t.Errorf("baseline permissions = %o, want world-readable 0644", perm)
		}
	}

	loaded, err := LoadBaseline(path, "example.com/mod")
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	if loaded.SchemaVersion != BaselineSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", loaded.SchemaVersion, BaselineSchemaVersion)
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
}

func TestSaveBaselineEmptySerializesArray(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.json")
	if err := SaveBaseline(&Baseline{GoModule: "example.com/mod"}, path); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"entries": []`) {
		t.Errorf("expected empty array in JSON, got:\n%s", data)
	}
}

func TestLoadBaselineValidationErrors(t *testing.T) {
	dir := t.TempDir()

	// Missing file preserves os.ErrNotExist.
	_, err := LoadBaseline(filepath.Join(dir, "missing.json"), "example.com/mod")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file err = %v, want os.ErrNotExist", err)
	}

	cases := []struct {
		name    string
		content string
		module  string
		wantSub string
	}{
		{
			name:    "corrupt JSON",
			content: `{not json`,
			module:  "example.com/mod",
			wantSub: "parsing baseline",
		},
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

func TestCompareBaselineExactNewResolvedPreservedAndDeleted(t *testing.T) {
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		GoModule:      "example.com/mod",
		Entries: []BaselineEntry{
			{ID: "a.go:F:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},    // still LIVED -> matched
			{ID: "a.go:F:ARITHMETIC_BASE#2", Original: "-", Replacement: "+"},    // now KILLED -> resolved
			{ID: "a.go:Gone:BRANCH_IF#1", Original: "x", Replacement: "true"},    // deleted func -> resolved
			{ID: "other.go:H:BRANCH_IF#1", Original: "y", Replacement: "false"},  // outside scope, exists -> preserved
			{ID: "deleted.go:Z:BRANCH_IF#1", Original: "z", Replacement: "true"}, // outside scope, deleted -> resolved
		},
	}

	mutants := []mutator.Mutant{
		makeMutant("a.go:F:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		makeMutant("a.go:F:ARITHMETIC_BASE#2", mutator.StatusKilled, "-", "+"),
		makeMutant("a.go:F:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="), // NEW survivor
		makeMutant("a.go:F:BRANCH_IF#1", mutator.StatusEquivalent, "ok", "true"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         ".gomutants-baseline.json",
		InScopeFiles: map[string]bool{"a.go": true},
		FileExists: func(rel string) bool {
			return rel == "other.go"
		},
	})

	if diff.Total != 5 {
		t.Errorf("Total = %d, want 5", diff.Total)
	}
	if len(diff.Matched) != 1 || diff.Matched[0].StableID != "a.go:F:ARITHMETIC_BASE#1" {
		t.Errorf("Matched = %+v, want [a.go:F:ARITHMETIC_BASE#1]", diff.Matched)
	}
	if !diff.MatchedIDs["a.go:F:ARITHMETIC_BASE#1"] {
		t.Error("MatchedIDs missing matched entry")
	}
	if len(diff.New) != 1 || diff.New[0].StableID != "a.go:F:CONDITIONALS_BOUNDARY#1" {
		t.Errorf("New = %+v, want [a.go:F:CONDITIONALS_BOUNDARY#1]", diff.New)
	}
	wantResolved := []string{
		"a.go:F:ARITHMETIC_BASE#2",
		"a.go:Gone:BRANCH_IF#1",
		"deleted.go:Z:BRANCH_IF#1",
	}
	gotResolved := make([]string, len(diff.Resolved))
	for i, r := range diff.Resolved {
		gotResolved[i] = r.ID
	}
	if !slices.Equal(gotResolved, wantResolved) {
		t.Errorf("Resolved = %v, want %v", gotResolved, wantResolved)
	}
	if len(diff.Preserved) != 1 || diff.Preserved[0].ID != "other.go:H:BRANCH_IF#1" {
		t.Errorf("Preserved = %+v, want [other.go:H:BRANCH_IF#1]", diff.Preserved)
	}
	if len(diff.ChurnMatches) != 0 {
		t.Errorf("ChurnMatches = %+v, want none", diff.ChurnMatches)
	}

	rep := diff.ToReport()
	if rep.Path != ".gomutants-baseline.json" || rep.Total != 5 || rep.Matched != 1 || rep.New != 1 || rep.Resolved != 3 || rep.ChurnMatched != 0 {
		t.Errorf("ToReport() = %+v", rep)
	}
}

func TestCompareBaselinePartialScope(t *testing.T) {
	// Under --changed-since, untouched entries in the same file must not be
	// marked Resolved, and Phase-2 churn fallback must be disabled.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "a.go:OldFunc:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			{ID: "a.go:Keep:BRANCH_IF#1", Original: "ok", Replacement: "true"},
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
	})
	if len(diff.Matched) != 1 || len(diff.New) != 1 || len(diff.Resolved) != 0 || len(diff.Preserved) != 1 {
		t.Errorf("PartialScope diff = matched:%d new:%d resolved:%d preserved:%d, want 1/1/0/1",
			len(diff.Matched), len(diff.New), len(diff.Resolved), len(diff.Preserved))
	}
}

func TestCompareBaselineChurnInitShift(t *testing.T) {
	// Inserting a new func init() above an existing baselined init() shifts
	// p.go:init:ARITHMETIC_BASE#1 -> p.go:init~2:ARITHMETIC_BASE#1.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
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
	if len(diff.ChurnMatches) != 1 {
		t.Fatalf("ChurnMatches = %+v, want 1", diff.ChurnMatches)
	}
	cm := diff.ChurnMatches[0]
	if cm.OldID != "p.go:init:ARITHMETIC_BASE#1" || cm.NewID != "p.go:init~2:ARITHMETIC_BASE#1" || cm.Reason != "repeated-decl-shift" {
		t.Errorf("ChurnMatch = %+v", cm)
	}

	// BuildUpdatedBaseline should refresh the ID to init~2 without requiring force.
	updated := BuildUpdatedBaseline("example.com/mod", diff, false)
	if len(updated.Entries) != 1 || updated.Entries[0].ID != "p.go:init~2:ARITHMETIC_BASE#1" {
		t.Errorf("updated entries = %+v, want refreshed init~2", updated.Entries)
	}
}

func TestCompareBaselineChurnRenamedFunctionAndReceiver(t *testing.T) {
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "p.go:oldHelper:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
			{ID: "p.go:(T).Run:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
		},
	}
	mutants := []mutator.Mutant{
		makeMutant("p.go:newHelper:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
		makeMutant("p.go:(*T).Run:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"p.go": true},
	})
	if len(diff.New) != 0 {
		t.Fatalf("expected 0 new survivors, got %+v", diff.New)
	}
	if len(diff.ChurnMatches) != 2 {
		t.Fatalf("ChurnMatches = %+v, want 2", diff.ChurnMatches)
	}
	for _, cm := range diff.ChurnMatches {
		if cm.Reason != "function-renamed" {
			t.Errorf("Reason = %q, want function-renamed", cm.Reason)
		}
	}
}

func TestCompareBaselineChurnNeverHijacksKilledOrStillPresentFunc(t *testing.T) {
	// 1. Old ID still exists as KILLED -> must NOT match a new survivor in a new function.
	// 2. Old function still has other mutants -> must NOT be treated as renamed.
	b := &Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries: []BaselineEntry{
			{ID: "p.go:Alpha:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			{ID: "p.go:Beta:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
		},
	}
	mutants := []mutator.Mutant{
		// Alpha's exact mutant is now KILLED.
		makeMutant("p.go:Alpha:ARITHMETIC_BASE#1", mutator.StatusKilled, "+", "-"),
		// Beta still exists (has another mutant), though its CONDITIONALS_BOUNDARY#1 disappeared.
		makeMutant("p.go:Beta:BRANCH_IF#1", mutator.StatusKilled, "x", "true"),
		// Two brand-new functions with matching (type, ordinal, orig, repl): must both be NEW!
		makeMutant("p.go:Gamma:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		makeMutant("p.go:Delta:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
	}

	diff := CompareBaseline(b, mutants, BaselineOptions{
		Path:         "b.json",
		InScopeFiles: map[string]bool{"p.go": true},
	})
	if len(diff.ChurnMatches) != 0 {
		t.Errorf("expected 0 churn matches, got %+v", diff.ChurnMatches)
	}
	if len(diff.New) != 2 {
		t.Errorf("expected 2 new survivors, got %+v", diff.New)
	}
	if len(diff.Resolved) != 2 {
		t.Errorf("expected 2 resolved entries, got %+v", diff.Resolved)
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

	t.Run("split function conflicts on anchor bijection", func(t *testing.T) {
		// OldA had two distinct survivors; they end up in two different new
		// functions NewA and NewB -> old anchor OldA maps to {NewA, NewB} ->
		// ambiguous split, must fail safely as new!
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:OldA:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:OldA:CONDITIONALS_BOUNDARY#1", Original: "<", Replacement: "<="},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:NewA:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("p.go:NewB:CONDITIONALS_BOUNDARY#1", mutator.StatusLived, "<", "<="),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 2 {
			t.Errorf("conflicting anchor bijection should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
		}
	})

	t.Run("ambiguous init shift fails safely as new", func(t *testing.T) {
		b := &Baseline{
			SchemaVersion: BaselineSchemaVersion,
			Entries: []BaselineEntry{
				{ID: "p.go:init:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "p.go:init~2:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			},
		}
		mutants := []mutator.Mutant{
			makeMutant("p.go:init~3:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
			makeMutant("p.go:init~4:ARITHMETIC_BASE#1", mutator.StatusLived, "+", "-"),
		}
		diff := CompareBaseline(b, mutants, BaselineOptions{
			Path:         "b.json",
			InScopeFiles: map[string]bool{"p.go": true},
		})
		if len(diff.ChurnMatches) != 0 || len(diff.New) != 2 {
			t.Errorf("ambiguous init shift should fail safely as new: churn=%+v new=%+v", diff.ChurnMatches, diff.New)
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
