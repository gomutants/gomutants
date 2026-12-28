package cache

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gomutants/gomutants/internal/mutator"
)

func testCacheHeader() Cache {
	return Cache{
		SchemaVersion: SchemaVersion,
		GoModule:      "example.com/mod",
		ToolVersion:   "1.0.0+abc",
		BuildTags:     "linux",
		TestFlags:     "-short",
		GoToolchain:   "go version go1.26.10",
	}
}

func TestMergeFilesAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	c1 := testCacheHeader()
	c1.CoverageKey = "key1"
	c1.CoverageProfile = "mode: set\n"
	c1.Entries = []Entry{
		{entryKey: entryKey{RelFile: "b.go", Line: 2, Col: 1, Type: "ARITHMETIC_BASE", StartOffset: 10, Original: "+", Replacement: "-"}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusLived.String()},
		{entryKey: entryKey{RelFile: "a.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", StartOffset: 5, Original: "+", Replacement: "-"}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusKilled.String()},
	}
	c2 := testCacheHeader()
	c2.CoverageKey = "key2" // differs -> cleared on merge
	c2.CoverageProfile = "mode: set\n"
	c2.Entries = []Entry{
		// Same key & hashes: EQUIVALENT upgrades LIVED.
		{entryKey: entryKey{RelFile: "b.go", Line: 2, Col: 1, Type: "ARITHMETIC_BASE", StartOffset: 10, Original: "+", Replacement: "-"}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusEquivalent.String()},
		// Same key & hashes: already KILLED stays KILLED (prev wins).
		{entryKey: entryKey{RelFile: "a.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", StartOffset: 5, Original: "+", Replacement: "-"}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusKilled.String(), DurationMs: 999},
		// New key.
		{entryKey: entryKey{RelFile: "c.go", Line: 3, Col: 1, Type: "BRANCH_IF", StartOffset: 20, Original: "if", Replacement: ""}, PkgHash: "p2", TestsHash: "t2", Status: mutator.StatusKilled.String()},
	}

	p1 := filepath.Join(dir, "c1.json")
	p2 := filepath.Join(dir, "c2.json")
	if err := Save(&c1, p1); err != nil {
		t.Fatal(err)
	}
	if err := Save(&c2, p2); err != nil {
		t.Fatal(err)
	}

	merged, err := MergeFiles([]string{p1, p2})
	if err != nil {
		t.Fatalf("MergeFiles: %v", err)
	}
	if merged.CoverageKey != "" || merged.CoverageProfile != "" {
		t.Errorf("expected cleared coverage when keys differ, got key=%q", merged.CoverageKey)
	}
	if len(merged.Entries) != 3 {
		t.Fatalf("len(Entries) = %d, want 3", len(merged.Entries))
	}
	// Sorted by RelFile: a.go, b.go, c.go
	if merged.Entries[0].RelFile != "a.go" || merged.Entries[0].DurationMs != 0 {
		t.Errorf("entry[0] = %+v", merged.Entries[0])
	}
	if merged.Entries[1].RelFile != "b.go" || merged.Entries[1].Status != mutator.StatusEquivalent.String() {
		t.Errorf("entry[1] = %+v, want EQUIVALENT", merged.Entries[1])
	}
	if merged.Entries[2].RelFile != "c.go" {
		t.Errorf("entry[2] = %+v", merged.Entries[2])
	}

	// Round-trip save & Load.
	out := filepath.Join(dir, "merged.json")
	if err := Save(merged, out); err != nil {
		t.Fatal(err)
	}
	loaded := Load(out, c1.GoModule, c1.ToolVersion, c1.BuildTags, c1.TestFlags, c1.GoToolchain)
	if len(loaded.Entries) != 3 {
		t.Fatalf("loaded entries = %d, want 3", len(loaded.Entries))
	}
}

func TestMergeSharedCoverageAndHashUpdate(t *testing.T) {
	c1 := testCacheHeader()
	c1.CoverageKey = "same"
	c1.CoverageProfile = "mode: set\n"
	c1.Entries = []Entry{
		{entryKey: entryKey{RelFile: "a.go", Line: 1}, PkgHash: "old", TestsHash: "t1", Status: mutator.StatusLived.String()},
		{entryKey: entryKey{RelFile: "b.go", Line: 2}, PkgHash: "p1", TestsHash: "t_old", Status: mutator.StatusLived.String()},
		{entryKey: entryKey{RelFile: "c.go", Line: 3}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusKilled.String()},
		{entryKey: entryKey{RelFile: "d.go", Line: 4}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusLived.String()},
	}
	c2 := testCacheHeader()
	c2.CoverageKey = "same"
	c2.CoverageProfile = "mode: set\n"
	c2.Entries = []Entry{
		// Different PkgHash -> newer entry replaces older.
		{entryKey: entryKey{RelFile: "a.go", Line: 1}, PkgHash: "new", TestsHash: "t1", Status: mutator.StatusKilled.String()},
		// Same PkgHash, different TestsHash -> newer entry replaces older.
		{entryKey: entryKey{RelFile: "b.go", Line: 2}, PkgHash: "p1", TestsHash: "t_new", Status: mutator.StatusKilled.String()},
		// Same hashes, prev KILLED + next EQUIVALENT -> prev KILLED wins (only LIVED upgrades).
		{entryKey: entryKey{RelFile: "c.go", Line: 3}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusEquivalent.String()},
		// Same hashes, prev LIVED + next KILLED -> prev LIVED wins (only EQUIVALENT upgrades).
		{entryKey: entryKey{RelFile: "d.go", Line: 4}, PkgHash: "p1", TestsHash: "t1", Status: mutator.StatusKilled.String()},
	}

	merged, err := Merge([]*Cache{&c1, &c2})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if merged.CoverageKey != "same" || merged.CoverageProfile != "mode: set\n" {
		t.Errorf("shared coverage not preserved: key=%q profile=%q", merged.CoverageKey, merged.CoverageProfile)
	}
	if merged.Entries[0].PkgHash != "new" || merged.Entries[0].Status != mutator.StatusKilled.String() {
		t.Errorf("a.go expected newer PkgHash entry to win, got %+v", merged.Entries[0])
	}
	if merged.Entries[1].TestsHash != "t_new" || merged.Entries[1].Status != mutator.StatusKilled.String() {
		t.Errorf("b.go expected newer TestsHash entry to win, got %+v", merged.Entries[1])
	}
	if merged.Entries[2].Status != mutator.StatusKilled.String() {
		t.Errorf("c.go expected KILLED to stay KILLED, got %+v", merged.Entries[2])
	}
	if merged.Entries[3].Status != mutator.StatusLived.String() {
		t.Errorf("d.go expected prev LIVED to stay when next is not EQUIVALENT, got %+v", merged.Entries[3])
	}

	// Single cache preserves coverage; missing profile on first or second clears coverage.
	single, err := Merge([]*Cache{&c1})
	if err != nil || single.CoverageKey != "same" {
		t.Fatalf("single cache merge: single=%+v err=%v", single, err)
	}
	cEmptyProf1 := c1
	cEmptyProf1.CoverageProfile = ""
	if m, _ := Merge([]*Cache{&cEmptyProf1, &c2}); m.CoverageKey != "" {
		t.Errorf("empty first profile should clear coverage")
	}
	cEmptyProf2 := c2
	cEmptyProf2.CoverageProfile = ""
	if m, _ := Merge([]*Cache{&c1, &cEmptyProf2}); m.CoverageKey != "" {
		t.Errorf("empty second profile should clear coverage")
	}

	// Empty coverage key is not shared.
	c1.CoverageKey = ""
	c2.CoverageKey = ""
	merged2, err := Merge([]*Cache{&c1, &c2})
	if err != nil {
		t.Fatal(err)
	}
	if merged2.CoverageKey != "" || merged2.CoverageProfile != "" {
		t.Errorf("empty coverage key should clear profile")
	}
}

func TestMergeErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := MergeFiles(nil); err == nil {
		t.Error("expected error on empty MergeFiles")
	}
	if _, err := Merge(nil); err == nil {
		t.Error("expected error on empty Merge")
	}
	if _, err := MergeFiles([]string{filepath.Join(dir, "missing.json")}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected wrapped os.ErrNotExist on missing file, got %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte("{"), 0o644)
	var synErr *json.SyntaxError
	if _, err := MergeFiles([]string{bad}); !errors.As(err, &synErr) {
		t.Errorf("expected wrapped json.SyntaxError on invalid JSON, got %v", err)
	}

	base := testCacheHeader()
	badSchemaFirst := testCacheHeader()
	badSchemaFirst.SchemaVersion = SchemaVersion - 1
	if _, err := Merge([]*Cache{&badSchemaFirst}); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Errorf("expected schema_version error on first cache, got %v", err)
	}

	mismatches := []struct {
		name    string
		mutate  func(*Cache)
		wantSub string
	}{
		{"schema_version", func(c *Cache) { c.SchemaVersion = SchemaVersion + 1 }, "cache #2 has unsupported schema_version"},
		{"go_module", func(c *Cache) { c.GoModule = "other/mod" }, "cache #2 go_module"},
		{"tool_version", func(c *Cache) { c.ToolVersion = "2.0.0" }, "cache #2 tool_version"},
		{"build_tags", func(c *Cache) { c.BuildTags = "darwin" }, "cache #2 build_tags"},
		{"test_flags", func(c *Cache) { c.TestFlags = "-race" }, "cache #2 test_flags"},
		{"go_toolchain", func(c *Cache) { c.GoToolchain = "go1.25" }, "cache #2 go_toolchain"},
	}
	for _, tc := range mismatches {
		t.Run(tc.name, func(t *testing.T) {
			other := testCacheHeader()
			tc.mutate(&other)
			_, err := Merge([]*Cache{&base, &other})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantSub)
			}
		})
	}
	// Verify cache #3 index calculation in 3-cache merge.
	thirdBadSchema := testCacheHeader()
	thirdBadSchema.SchemaVersion = SchemaVersion + 1
	if _, err := Merge([]*Cache{&base, &base, &thirdBadSchema}); err == nil || !strings.Contains(err.Error(), "cache #3") {
		t.Errorf("expected cache #3 error, got %v", err)
	}
	thirdBadMod := testCacheHeader()
	thirdBadMod.GoModule = "other"
	if _, err := Merge([]*Cache{&base, &base, &thirdBadMod}); err == nil || !strings.Contains(err.Error(), "cache #3") {
		t.Errorf("expected cache #3 module error, got %v", err)
	}
}
