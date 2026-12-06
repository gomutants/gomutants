package cache

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/mutator"
)

const (
	testModule  = "github.com/example/proj"
	testVersion = "0.1.0"
)

func TestHashFile_StableAndContentSensitive(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	mustWrite(t, p, "package x\n")

	h1, err := hashFile(p)
	if err != nil {
		t.Fatalf("hash1: %v", err)
	}
	h2, err := hashFile(p)
	if err != nil {
		t.Fatalf("hash2: %v", err)
	}
	if h1 != h2 {
		t.Fatalf("hash not stable: %s vs %s", h1, h2)
	}

	mustWrite(t, p, "package x\n\n")
	h3, err := hashFile(p)
	if err != nil {
		t.Fatalf("hash3: %v", err)
	}
	if h3 == h1 {
		t.Fatalf("hash unchanged after content edit: %s", h3)
	}
}

func TestHashFile_Missing(t *testing.T) {
	if _, err := hashFile(filepath.Join(t.TempDir(), "nope.go")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestHasher_UsesSrcCacheBeforeDisk(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	mustWrite(t, p, "DISK CONTENT\n")

	h := NewHasher(map[string][]byte{p: []byte("MEMORY CONTENT\n")}, Deps{})
	got, err := h.file(p)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	want, err := hashFile(p)
	if err != nil {
		t.Fatalf("disk hash: %v", err)
	}
	if got == want {
		t.Fatalf("hasher used disk content, expected srcCache hit")
	}
}

func TestHasher_SetSrcCacheAttachesAfterConstruction(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	mustWrite(t, p, "DISK CONTENT\n")

	h := NewHasher(nil, Deps{})
	h.SetSrcCache(map[string][]byte{p: []byte("MEMORY CONTENT\n")})

	got, err := h.file(p)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	disk, err := hashFile(p)
	if err != nil {
		t.Fatalf("disk hash: %v", err)
	}
	if got == disk {
		t.Fatalf("SetSrcCache attachment didn't take effect — hasher hashed the disk file")
	}
}

func TestHasher_SetSrcCacheDropsFileMemo(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	mustWrite(t, p, "DISK CONTENT\n")

	h := NewHasher(nil, Deps{})
	disk, err := h.file(p)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.SetSrcCache(map[string][]byte{p: []byte("MEMORY CONTENT\n")})

	got, err := h.file(p)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if got == disk {
		t.Fatalf("file returned the hash memoized from disk before SetSrcCache")
	}
}

func TestHasher_SetSrcCacheDropsDirMemo(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	mustWrite(t, p, "package x\n")

	h := NewHasher(nil, Deps{})
	before, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	h.SetSrcCache(map[string][]byte{p: []byte("package x // edited\n")})

	after, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	if after == before {
		t.Fatalf("hashPkgFiles returned the directory hash memoized before SetSrcCache")
	}
}

func TestHasher_SetSrcCacheKeepsTestFileMemos(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "x.go")
	test := filepath.Join(dir, "x_test.go")
	mustWrite(t, src, "package x\n")
	mustWrite(t, test, "package x // before\n")

	h := NewHasher(nil, Deps{})
	before, err := h.file(test)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	mustWrite(t, test, "package x // edited mid-run\n")
	h.SetSrcCache(map[string][]byte{src: []byte("package x\n")})

	got, err := h.file(test)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if got != before {
		t.Fatalf("file re-read a test file; its pre-run hash was dropped")
	}
}

func TestHasher_SetSrcCacheKeepsOtherDirMemos(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(a, "a.go"), "package a\n")
	mustWrite(t, filepath.Join(b, "b.go"), "package b\n")

	h := NewHasher(nil, Deps{})
	before, err := h.hashPkgFiles(b)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	mustWrite(t, filepath.Join(b, "b.go"), "package b // edited\n")
	h.SetSrcCache(map[string][]byte{filepath.Join(a, "a.go"): []byte("package a\n")})

	got, err := h.hashPkgFiles(b)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	if got != before {
		t.Fatalf("hashPkgFiles dropped the memo of a directory SetSrcCache holds no file in")
	}
}

func freshPkgHash(t *testing.T, dir string, srcCache map[string][]byte, embeds map[string][]string) string {
	t.Helper()
	h := NewHasher(srcCache, Deps{EmbedFiles: embeds})
	v, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles(%s): %v", dir, err)
	}
	return v
}

func TestHasher_SetSrcCacheRehashesExcludedSibling(t *testing.T) {
	dir := t.TempDir()
	src, gen := filepath.Join(dir, "x.go"), filepath.Join(dir, "gen.go")
	mustWrite(t, src, "package x\n")
	mustWrite(t, gen, "package x // before\n")

	h := NewHasher(nil, Deps{})
	if _, err := h.file(gen); err != nil {
		t.Fatalf("hash: %v", err)
	}
	mustWrite(t, gen, "package x // edited during the baseline\n")
	srcCache := map[string][]byte{src: []byte("package x\n")}
	h.SetSrcCache(srcCache)

	got, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	if got != freshPkgHash(t, dir, srcCache, nil) {
		t.Fatalf("hashPkgFiles kept the pre-coverage hash of a sibling srcCache does not hold")
	}
}

func TestHasher_SetSrcCacheRehashesEmbedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	src, data := filepath.Join(dir, "x.go"), filepath.Join(dir, "data", "schema.json")
	mustWrite(t, src, "package x\n")
	mustWrite(t, data, "{}\n")
	embeds := map[string][]string{dir: {"data/schema.json"}}

	h := NewHasher(nil, Deps{EmbedFiles: embeds})
	if _, err := h.file(data); err != nil {
		t.Fatalf("hash: %v", err)
	}
	mustWrite(t, data, "{\"edited\": true}\n")
	srcCache := map[string][]byte{src: []byte("package x\n")}
	h.SetSrcCache(srcCache)

	got, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	if got != freshPkgHash(t, dir, srcCache, embeds) {
		t.Fatalf("hashPkgFiles kept the pre-coverage hash of an embedded file")
	}
}

func TestHasher_SetSrcCacheSnapshotsPkgHash(t *testing.T) {
	dir := t.TempDir()
	src, gen := filepath.Join(dir, "x.go"), filepath.Join(dir, "gen.go")
	mustWrite(t, src, "package x\n")
	mustWrite(t, gen, "package x // as measured\n")
	srcCache := map[string][]byte{src: []byte("package x\n")}
	want := freshPkgHash(t, dir, srcCache, nil)

	h := NewHasher(nil, Deps{})
	h.SetSrcCache(srcCache)
	mustWrite(t, gen, "package x // edited during the mutant run\n")

	got, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles: %v", err)
	}
	if got != want {
		t.Fatalf("hashPkgFiles hashed the package on first use, not when SetSrcCache froze its sources")
	}
}

func TestSaveLoad_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.json")
	c := &Cache{
		SchemaVersion: SchemaVersion,
		GoModule:      testModule,
		ToolVersion:   testVersion,
		Entries: []Entry{
			{
				entryKey: entryKey{
					RelFile: "pkg/x.go", Line: 10, Col: 5,
					Type: "ARITHMETIC_BASE", StartOffset: 100,
					Original: "+", Replacement: "-",
				},
				PkgHash: "abc", TestsHash: "def",
				Status: "KILLED", DurationMs: 42, Rechecked: true,
			},
		},
	}
	if err := Save(c, path); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := Load(path, testModule, testVersion, "", "", "")
	if len(got.Entries) != 1 || got.Entries[0] != c.Entries[0] {
		t.Fatalf("round-trip mismatch: %+v", got.Entries)
	}
}

func TestSaveLoad_RoundTripCoverageFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.json")
	profileBody := "mode: set\npkg/x.go:1.2,3.4 1 1\n"
	c := &Cache{
		SchemaVersion:   SchemaVersion,
		GoModule:        testModule,
		ToolVersion:     testVersion,
		CoverageKey:     "deadbeefcafe",
		CoverageProfile: profileBody,
	}
	if err := Save(c, path); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := Load(path, testModule, testVersion, "", "", "")
	if got.CoverageKey != "deadbeefcafe" {
		t.Errorf("CoverageKey not preserved: got %q", got.CoverageKey)
	}
	if got.CoverageProfile != profileBody {
		t.Errorf("CoverageProfile not preserved: got %q", got.CoverageProfile)
	}
}

func TestLoad_EmptyPath(t *testing.T) {
	c := Load("", testModule, testVersion, "", "", "")
	if c == nil || len(c.Entries) != 0 {
		t.Fatalf("expected empty cache, got %+v", c)
	}
	if c.GoModule != testModule || c.ToolVersion != testVersion {
		t.Fatalf("metadata not stamped: %+v", c)
	}
}

func TestLoad_Missing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nonexistent.json")
	c := Load(p, testModule, testVersion, "", "", "")
	if len(c.Entries) != 0 {
		t.Fatalf("expected empty cache for missing file, got %d entries", len(c.Entries))
	}
}

func TestLoad_GarbageJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.json")
	mustWrite(t, p, "{not json")
	c := Load(p, testModule, testVersion, "", "", "")
	if len(c.Entries) != 0 {
		t.Fatal("expected empty cache for garbage")
	}
}

func TestLoad_SchemaVersionMismatch(t *testing.T) {
	for _, ver := range []int{2, 6, 12, 13, 99} {
		p := filepath.Join(t.TempDir(), "cache.json")
		mustWrite(t, p, fmt.Sprintf(`{"schema_version":%d,"go_module":"%s","tool_version":"%s","entries":[{"rel_file":"x.go","status":"KILLED"}]}`, ver, testModule, testVersion))
		c := Load(p, testModule, testVersion, "", "", "")
		if len(c.Entries) != 0 {
			t.Errorf("schema_version=%d should be discarded under SchemaVersion=%d, got %d entries", ver, SchemaVersion, len(c.Entries))
		}
	}
}

// TestLoad_SchemaVersionPinned hardcodes the current on-disk schema number
// so that nudging SchemaVersion without intent is caught.
func TestLoad_SchemaVersionPinned(t *testing.T) {
	if SchemaVersion != 14 {
		t.Fatalf("SchemaVersion = %d; update this pinned test and the on-disk fixture deliberately", SchemaVersion)
	}
	p := filepath.Join(t.TempDir(), "cache.json")
	mustWrite(t, p, fmt.Sprintf(`{"schema_version":14,"go_module":"%s","tool_version":"%s","entries":[{"rel_file":"x.go","status":"KILLED"}]}`, testModule, testVersion))
	c := Load(p, testModule, testVersion, "", "", "")
	if len(c.Entries) != 1 {
		t.Fatalf("a literal-version-14 cache must load under SchemaVersion=14, got %d entries", len(c.Entries))
	}
}

func TestLoad_ModuleMismatch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.json")
	mustWrite(t, p, fmt.Sprintf(`{"schema_version":%d,"go_module":"other/mod","tool_version":"%s","entries":[{"rel_file":"x.go","status":"KILLED"}]}`, SchemaVersion, testVersion))
	c := Load(p, testModule, testVersion, "", "", "")
	if len(c.Entries) != 0 {
		t.Fatal("expected empty cache for module mismatch")
	}
}

func TestLoad_ToolVersionMismatch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.json")
	mustWrite(t, p, fmt.Sprintf(`{"schema_version":%d,"go_module":"%s","tool_version":"0.0.9","entries":[{"rel_file":"x.go","status":"KILLED"}]}`, SchemaVersion, testModule))
	c := Load(p, testModule, testVersion, "", "", "")
	if len(c.Entries) != 0 {
		t.Fatal("expected empty cache for tool-version mismatch")
	}
}

var loadGateDims = []struct {
	name    string
	jsonKey string
	stored  string
	other   string
	load    func(path, value string) *Cache
	get     func(c *Cache) string
}{
	{
		name: "build tags", jsonKey: "build_tags",
		stored: "integration", other: "e2e",
		load: func(p, v string) *Cache { return Load(p, testModule, testVersion, v, "", "") },
		get:  func(c *Cache) string { return c.BuildTags },
	},
	{
		name: "test flags", jsonKey: "test_flags",
		stored: "-rapid.checks=20", other: "-short",
		load: func(p, v string) *Cache { return Load(p, testModule, testVersion, "", v, "") },
		get:  func(c *Cache) string { return c.TestFlags },
	},
	{
		name: "go toolchain", jsonKey: "go_toolchain",
		stored: "go1.26.1", other: "go1.27.0",
		load: func(p, v string) *Cache { return Load(p, testModule, testVersion, "", "", v) },
		get:  func(c *Cache) string { return c.GoToolchain },
	},
}

func writeGateFixture(t *testing.T, jsonKey, value string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cache.json")
	field := ""
	if jsonKey != "" {
		field = fmt.Sprintf(`"%s":"%s",`, jsonKey, value)
	}
	mustWrite(t, p, fmt.Sprintf(
		`{"schema_version":%d,"go_module":"%s","tool_version":"%s",%s"entries":[{"rel_file":"x.go","status":"KILLED"}]}`,
		SchemaVersion, testModule, testVersion, field))
	return p
}

func TestLoad_MetadataGateDimensions(t *testing.T) {
	for _, dim := range loadGateDims {
		t.Run(dim.name, func(t *testing.T) {
			p := writeGateFixture(t, dim.jsonKey, dim.stored)
			if c := dim.load(p, dim.other); len(c.Entries) != 0 {
				t.Errorf("%s=%q must discard cache built with %q", dim.name, dim.other, dim.stored)
			}
			if c := dim.load(p, ""); len(c.Entries) != 0 {
				t.Errorf("unset %s must discard cache built with %q", dim.name, dim.stored)
			}
			if c := dim.load(p, dim.stored); len(c.Entries) != 1 {
				t.Errorf("matching %s=%q must reuse cache", dim.name, dim.stored)
			}
		})
	}
}

func TestLoad_MetadataGateBackCompat(t *testing.T) {
	for _, dim := range loadGateDims {
		t.Run(dim.name, func(t *testing.T) {
			p := writeGateFixture(t, "", "")
			if c := dim.load(p, ""); len(c.Entries) != 1 {
				t.Errorf("cache with omitted %s must stay reusable for unset run", dim.jsonKey)
			}
		})
	}
}

func TestLoad_MetadataGateStampsRequested(t *testing.T) {
	for _, dim := range loadGateDims {
		t.Run(dim.name, func(t *testing.T) {
			p := writeGateFixture(t, dim.jsonKey, dim.stored)
			c := dim.load(p, dim.other)
			if got := dim.get(c); got != dim.other {
				t.Errorf("discarded cache stamped %s=%q, want %q", dim.name, got, dim.other)
			}
		})
	}
}

func TestSave_CreatesParentDir(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "deeply", "nested", "cache.json")
	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	if err := Save(c, path); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file not created: %v", err)
	}
	if runtime.GOOS != "windows" {
		refDir := filepath.Join(t.TempDir(), "ref")
		if err := os.Mkdir(refDir, 0o755); err != nil {
			t.Fatalf("mkdir ref: %v", err)
		}
		refInfo, err := os.Stat(refDir)
		if err != nil {
			t.Fatalf("stat ref: %v", err)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatalf("stat parent dir: %v", err)
		}
		if got, want := dirInfo.Mode().Perm(), refInfo.Mode().Perm(); got != want {
			t.Errorf("parent dir mode = %04o, want %04o", got, want)
		}
	}
}

func TestSave_EmptyPathIsNoOp(t *testing.T) {
	if err := Save(&Cache{}, ""); err != nil {
		t.Fatalf("save empty: %v", err)
	}
}

func TestSave_LeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.json")
	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	if err := Save(c, path); err != nil {
		t.Fatalf("save: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "cache.json" {
		t.Fatalf("expected only cache.json, got %v", entries)
	}
}

func TestSave_RewriteIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.json")

	first := &Cache{
		SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion,
		Entries: []Entry{{entryKey: entryKey{RelFile: "a.go", Line: 1, Type: "ARITHMETIC_BASE"}, Status: mutator.StatusKilled.String()}},
	}
	if err := Save(first, path); err != nil {
		t.Fatalf("save 1: %v", err)
	}

	second := &Cache{
		SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion,
		Entries: []Entry{{entryKey: entryKey{RelFile: "b.go", Line: 2, Type: "ARITHMETIC_BASE"}, Status: mutator.StatusLived.String()}},
	}
	if err := Save(second, path); err != nil {
		t.Fatalf("save 2: %v", err)
	}

	got := Load(path, testModule, testVersion, "", "", "")
	if len(got.Entries) != 1 || got.Entries[0].RelFile != "b.go" {
		t.Fatalf("rewrite did not replace cleanly: %+v", got.Entries)
	}
}

func TestCommitTempFile_WriteErrorCleansUp(t *testing.T) {
	dir := t.TempDir()
	tmp, err := os.CreateTemp(dir, ".gomutants-cache-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	tmpName := tmp.Name()
	_ = tmp.Close()

	dst := filepath.Join(dir, "cache.json")
	if commitTempFile(tmp, []byte("{}"), dst) == nil {
		t.Fatal("expected error writing to closed temp file")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("destination should not exist after write error, stat err = %v", err)
	}
	if _, err := os.Stat(tmpName); !os.IsNotExist(err) {
		t.Errorf("temp file should be removed after write error, stat err = %v", err)
	}
}

type lookupCase struct {
	name           string
	priorStatus    mutator.MutantStatus
	pkgHashMatch   bool
	testsHashMatch bool
	wantHit        bool
}

func TestLookup_HitMissMatrix(t *testing.T) {
	cases := []lookupCase{
		{"killed all match", mutator.StatusKilled, true, true, true},
		{"killed pkg mismatch", mutator.StatusKilled, false, true, false},
		{"killed tests mismatch", mutator.StatusKilled, true, false, false},
		{"lived all match", mutator.StatusLived, true, true, true},
		{"lived pkg mismatch", mutator.StatusLived, false, true, false},
		{"lived tests mismatch", mutator.StatusLived, true, false, false},
		{"timed_out all match", mutator.StatusTimedOut, true, true, true},
		{"timed_out tests mismatch", mutator.StatusTimedOut, true, false, false},
		{"timed_out pkg mismatch", mutator.StatusTimedOut, false, true, false},
		{"equivalent all match", mutator.StatusEquivalent, true, true, true},
		{"equivalent tests mismatch", mutator.StatusEquivalent, true, false, false},
		{"not_viable pkg match ignores tests", mutator.StatusNotViable, true, false, true},
		{"not_viable pkg mismatch", mutator.StatusNotViable, false, false, false},
		{"infra_error never reused", mutator.StatusInfraError, true, true, false},
		{"not_covered never reused", mutator.StatusNotCovered, true, true, false},
		{"pending never reused", mutator.StatusPending, true, true, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runLookupCase(t, tc)
		})
	}
}

func runLookupCase(t *testing.T, tc lookupCase) {
	t.Helper()
	dir := t.TempDir()
	prodPath := filepath.Join(dir, "x.go")
	testPath := filepath.Join(dir, "x_test.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, testPath, "package x\n")

	pkgHash := mustPkgHash(t, dir)
	testsHash := mustTestsHash(t, dir, Deps{})
	storedPkg := pkgHash
	storedTests := testsHash
	if !tc.pkgHashMatch {
		storedPkg = "stale-pkg"
	}
	if !tc.testsHashMatch {
		storedTests = "stale-tests"
	}

	c := &Cache{
		SchemaVersion: SchemaVersion,
		GoModule:      testModule,
		ToolVersion:   testVersion,
		Entries: []Entry{{
			entryKey: entryKey{
				RelFile: "x.go", Line: 1, Col: 1,
				Type: "ARITHMETIC_BASE", StartOffset: 0,
				Original: "+", Replacement: "-",
			},
			PkgHash: storedPkg, TestsHash: storedTests,
			Status: tc.priorStatus.String(), DurationMs: 7,
		}},
	}
	mutants := []mutator.Mutant{{
		ID: 1, Type: mutator.ArithmeticBase,
		File: prodPath, RelFile: "x.go",
		Line: 1, Col: 1, StartOffset: 0,
		Original: "+", Replacement: "-",
		Status: mutator.StatusPending,
	}}

	hits := c.Lookup(mutants, NewHasher(nil, Deps{}))
	if tc.wantHit {
		if hits != 1 {
			t.Fatalf("expected hit, got %d hits", hits)
		}
		if !mutants[0].FromCache {
			t.Fatal("FromCache not set")
		}
		if mutants[0].Status != tc.priorStatus {
			t.Fatalf("Status=%s, want %s", mutants[0].Status, tc.priorStatus)
		}
		if mutants[0].Duration != 7*time.Millisecond {
			t.Fatalf("Duration=%v, want 7ms", mutants[0].Duration)
		}
	} else {
		if hits != 0 {
			t.Fatalf("expected miss, got %d hits", hits)
		}
		if mutants[0].FromCache {
			t.Fatal("FromCache set on miss")
		}
		if mutants[0].Status != mutator.StatusPending {
			t.Fatalf("Status=%s, want PENDING", mutants[0].Status)
		}
	}
}

func TestLookup_NonPendingNotTouched(t *testing.T) {
	dir := t.TempDir()
	prodPath := filepath.Join(dir, "x.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, filepath.Join(dir, "x_test.go"), "package x\n")

	c := &Cache{
		SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion,
		Entries: []Entry{{
			entryKey: entryKey{RelFile: "x.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  mustPkgHash(t, dir), TestsHash: mustTestsHash(t, dir, Deps{}), Status: "KILLED",
		}},
	}
	mutants := []mutator.Mutant{{
		ID: 1, Type: mutator.ArithmeticBase,
		File: prodPath, RelFile: "x.go", Line: 1, Col: 1,
		Original: "+", Replacement: "-", Status: mutator.StatusNotCovered,
	}}
	if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 0 {
		t.Fatalf("expected 0 hits on non-pending mutant, got %d", hits)
	}
	if mutants[0].Status != mutator.StatusNotCovered {
		t.Fatalf("Status changed: %s", mutants[0].Status)
	}
}

func TestLookup_UnknownIdentityKey(t *testing.T) {
	dir := t.TempDir()
	prodPath := filepath.Join(dir, "x.go")
	mustWrite(t, prodPath, "package x\n")

	c := &Cache{
		Entries: []Entry{{
			entryKey: entryKey{RelFile: "other.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  mustPkgHash(t, dir), Status: "KILLED",
		}},
	}
	mutants := []mutator.Mutant{{
		ID: 1, File: prodPath, RelFile: "x.go", Line: 1, Col: 1,
		Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusPending,
	}}
	if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 0 {
		t.Fatalf("expected miss, got %d", hits)
	}
}

func TestLookup_NilCache(t *testing.T) {
	mutants := []mutator.Mutant{{Status: mutator.StatusPending}}
	var c *Cache
	if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 0 {
		t.Fatalf("nil cache should return 0 hits, got %d", hits)
	}
}

func TestLookup_CorruptedStatusFallsThrough(t *testing.T) {
	dir := t.TempDir()
	prodPath := filepath.Join(dir, "x.go")
	mustWrite(t, prodPath, "package x\n")

	c := &Cache{
		Entries: []Entry{{
			entryKey: entryKey{RelFile: "x.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  mustPkgHash(t, dir), Status: "WAT",
		}},
	}
	mutants := []mutator.Mutant{{
		ID: 1, File: prodPath, RelFile: "x.go", Line: 1, Col: 1,
		Type: mutator.ArithmeticBase, Original: "+", Replacement: "-", Status: mutator.StatusPending,
	}}
	if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 0 {
		t.Fatalf("corrupted status must miss, got %d hits", hits)
	}
}

func TestUpdate_KeepsUnchangedCarriesNewDropsStale(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, "pkga")
	dirB := filepath.Join(root, "pkgb")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(dirA, "file_a.go"), "package a\n")
	mustWrite(t, filepath.Join(dirB, "file_b.go"), "package b\n// v1\n")

	c := &Cache{
		SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion,
		Entries: []Entry{
			{
				entryKey: entryKey{RelFile: filepath.Join("pkga", "file_a.go"), Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  mustPkgHash(t, dirA), Status: "KILLED",
			},
			{
				entryKey: entryKey{RelFile: filepath.Join("pkgb", "file_b.go"), Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  mustPkgHash(t, dirB), Status: "KILLED",
			},
		},
	}

	mustWrite(t, filepath.Join(dirB, "file_b.go"), "package b\n// v2\n")

	mutants := []mutator.Mutant{{
		ID: 1, Type: mutator.ArithmeticBase,
		File: filepath.Join(dirB, "file_b.go"), RelFile: filepath.Join("pkgb", "file_b.go"),
		Line: 5, Col: 3, Original: "*", Replacement: "/",
		Status: mutator.StatusLived, Duration: 11 * time.Millisecond,
	}}

	c.Update(mutants, NewHasher(nil, Deps{}), root)

	if len(c.Entries) != 2 {
		t.Fatalf("expected 2 entries (file_a kept + file_b new), got %d: %+v", len(c.Entries), c.Entries)
	}

	relA := filepath.Join("pkga", "file_a.go")
	relB := filepath.Join("pkgb", "file_b.go")
	var sawA, sawNewB bool
	for _, e := range c.Entries {
		if e.RelFile == relA && e.Status == mutator.StatusKilled.String() {
			sawA = true
		}
		if e.RelFile == relB && e.Line == 5 && e.Status == mutator.StatusLived.String() {
			sawNewB = true
			if e.DurationMs != 11 {
				t.Errorf("DurationMs=%d, want 11", e.DurationMs)
			}
		}
		if e.RelFile == relB && e.Line == 1 {
			t.Errorf("stale file_b entry not dropped: %+v", e)
		}
	}
	if !sawA {
		t.Error("file_a entry was dropped — should be kept (package unchanged)")
	}
	if !sawNewB {
		t.Error("new file_b entry not added")
	}
}

func TestUpdate_DropsSiblingEntriesOnPackageChange(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.go")
	bPath := filepath.Join(root, "b.go")
	mustWrite(t, aPath, "package x\n")
	mustWrite(t, bPath, "package x\n// v1\n")

	c := &Cache{
		SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion,
		Entries: []Entry{{
			entryKey: entryKey{RelFile: "a.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  mustPkgHash(t, root), Status: "KILLED",
		}},
	}

	mustWrite(t, bPath, "package x\n// v2\n")
	c.Update(nil, NewHasher(nil, Deps{}), root)

	if len(c.Entries) != 0 {
		t.Errorf("entry for a.go survived a sibling edit: %+v", c.Entries)
	}
}

func TestUpdate_StatusFiltering(t *testing.T) {
	root := t.TempDir()
	prodPath := filepath.Join(root, "x.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, filepath.Join(root, "x_test.go"), "package x\n")

	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	mutants := []mutator.Mutant{
		mkMutant(prodPath, 1, mutator.StatusNotCovered),
		mkMutant(prodPath, 2, mutator.StatusPending),
		mkMutant(prodPath, 3, mutator.StatusKilled),
		mkMutant(prodPath, 4, mutator.StatusLived),
		mkMutant(prodPath, 5, mutator.StatusTimedOut),
		mkMutant(prodPath, 6, mutator.StatusNotViable),
		mkMutant(prodPath, 7, mutator.StatusInfraError),
		mkMutant(prodPath, 8, mutator.StatusEquivalent),
	}
	c.Update(mutants, NewHasher(nil, Deps{}), root)

	if len(c.Entries) != 5 {
		t.Fatalf("expected 5 cacheable entries, got %d: %+v", len(c.Entries), c.Entries)
	}
	for _, e := range c.Entries {
		if _, ok := reusableStatus[e.Status]; !ok {
			t.Errorf("non-cacheable status %q persisted: %+v", e.Status, e)
		}
	}
}

func TestUpdateLookup_RoundTripsRechecked(t *testing.T) {
	root := t.TempDir()
	prodPath := filepath.Join(root, "x.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, filepath.Join(root, "x_test.go"), "package x\n")

	rechecked := mkMutant(prodPath, 1, mutator.StatusLived)
	rechecked.Rechecked = true
	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	c.Update([]mutator.Mutant{rechecked, mkMutant(prodPath, 2, mutator.StatusKilled)}, NewHasher(nil, Deps{}), root)

	mutants := []mutator.Mutant{mkMutant(prodPath, 1, mutator.StatusPending), mkMutant(prodPath, 2, mutator.StatusPending)}
	if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 2 {
		t.Fatalf("Lookup hits = %d, want 2", hits)
	}
	if !mutants[0].Rechecked || mutants[1].Rechecked {
		t.Errorf("Rechecked = %v, %v after round trip, want true, false", mutants[0].Rechecked, mutants[1].Rechecked)
	}
}

func TestUpdate_TestsHashStampedWhenGated(t *testing.T) {
	root := t.TempDir()
	prodPath := filepath.Join(root, "x.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, filepath.Join(root, "x_test.go"), "package x\n")

	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	mutants := []mutator.Mutant{
		mkMutant(prodPath, 1, mutator.StatusKilled),
		mkMutant(prodPath, 2, mutator.StatusLived),
		mkMutant(prodPath, 3, mutator.StatusTimedOut),
		mkMutant(prodPath, 4, mutator.StatusNotViable),
		mkMutant(prodPath, 5, mutator.StatusEquivalent),
	}
	c.Update(mutants, NewHasher(nil, Deps{}), root)

	for _, e := range c.Entries {
		if e.Status == mutator.StatusNotViable.String() {
			if e.TestsHash != "" {
				t.Errorf("NOT_VIABLE entry has tests_hash %q (should be empty): %+v", e.TestsHash, e)
			}
		} else if e.TestsHash == "" {
			t.Errorf("%s entry missing tests_hash: %+v", e.Status, e)
		}
	}
}

func TestUpdate_OverwritesPriorEntryAtSameKey(t *testing.T) {
	root := t.TempDir()
	prodPath := filepath.Join(root, "x.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, filepath.Join(root, "x_test.go"), "package x\n")

	c := &Cache{
		SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion,
		Entries: []Entry{{
			entryKey: entryKey{RelFile: "x.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  mustPkgHash(t, root), TestsHash: "old-tests", Status: "LIVED", DurationMs: 1,
		}},
	}
	mutants := []mutator.Mutant{{
		ID: 1, Type: mutator.ArithmeticBase,
		File: prodPath, RelFile: "x.go", Line: 1, Col: 1,
		Original: "+", Replacement: "-",
		Status: mutator.StatusKilled, Duration: 99 * time.Millisecond,
	}}
	c.Update(mutants, NewHasher(nil, Deps{}), root)

	if len(c.Entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(c.Entries))
	}
	e := c.Entries[0]
	if e.Status != mutator.StatusKilled.String() || e.DurationMs != 99 {
		t.Errorf("entry not overwritten: %+v", e)
	}
	if e.TestsHash == "old-tests" {
		t.Errorf("tests_hash not refreshed: %+v", e)
	}
}

func TestUpdate_DeterministicOrder(t *testing.T) {
	root := t.TempDir()
	prodPath := filepath.Join(root, "x.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, filepath.Join(root, "x_test.go"), "package x\n")

	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	mutants := []mutator.Mutant{
		mkMutantAt(prodPath, "x.go", 5, 1, mutator.StatusKilled),
		mkMutantAt(prodPath, "x.go", 1, 1, mutator.StatusKilled),
		mkMutantAt(prodPath, "x.go", 3, 1, mutator.StatusKilled),
	}
	c.Update(mutants, NewHasher(nil, Deps{}), root)

	for i := 1; i < len(c.Entries); i++ {
		if c.Entries[i-1].Line >= c.Entries[i].Line {
			t.Errorf("entries not sorted by line: %+v", c.Entries)
		}
	}
}

func mustWrite(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func mustPkgHash(t *testing.T, dir string) string {
	t.Helper()
	h, err := NewHasher(nil, Deps{}).hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles(%s): %v", dir, err)
	}
	return h
}

func mustTestsHash(t *testing.T, dir string, deps Deps) string {
	t.Helper()
	h, err := NewHasher(nil, deps).hashPkgTests(dir)
	if err != nil {
		t.Fatalf("hashPkgTests(%s): %v", dir, err)
	}
	return h
}

func mkMutant(prodPath string, line int, status mutator.MutantStatus) mutator.Mutant {
	return mkMutantAt(prodPath, filepath.Base(prodPath), line, 1, status)
}

func mkMutantAt(prodPath, relFile string, line, col int, status mutator.MutantStatus) mutator.Mutant {
	return mutator.Mutant{
		ID:          line,
		Type:        mutator.ArithmeticBase,
		File:        prodPath,
		RelFile:     relFile,
		Line:        line,
		Col:         col,
		StartOffset: line * 10,
		Original:    "+",
		Replacement: "-",
		Status:      status,
		Duration:    1 * time.Millisecond,
	}
}

func setupCoverageProject(t *testing.T) (projectDir string, pkgDir string) {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "go.mod"), "module testmod\n\ngo 1.26\n")
	mustWrite(t, filepath.Join(dir, "go.sum"), "")
	mustWrite(t, filepath.Join(dir, "x.go"), "package testmod\nfunc Add(a, b int) int { return a + b }\n")
	mustWrite(t, filepath.Join(dir, "x_test.go"), "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) {}\n")
	return dir, dir
}

func TestHashCoverageInputs_StableAcrossCalls(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	in := CoverageKeyInput{PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "toolchain-x", EnvSnapshot: "env-x"}
	h1, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
	if err != nil {
		t.Fatalf("hash1: %v", err)
	}
	h2, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
	if err != nil {
		t.Fatalf("hash2: %v", err)
	}
	if h1 != h2 {
		t.Fatalf("hash not stable across runs: %s vs %s", h1, h2)
	}
}

func TestHashCoverageInputs_DetectsEachInputChange(t *testing.T) {
	hash := func(t *testing.T, in CoverageKeyInput) string {
		t.Helper()
		h, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
		if err != nil {
			t.Fatalf("hash: %v", err)
		}
		return h
	}
	const (
		baseCoverPkg  = "./..."
		baseToolchain = "go1.26"
		baseEnv       = "GOEXPERIMENT=|"
	)
	baseline := func(t *testing.T) (string, string) {
		dir, pkg := setupCoverageProject(t)
		return dir, hash(t, CoverageKeyInput{
			PkgDirs:     []string{pkg},
			ProjectDir:  dir,
			CoverPkg:    baseCoverPkg,
			Toolchain:   baseToolchain,
			EnvSnapshot: baseEnv,
		})
	}

	tests := []struct {
		name                                      string
		write                                     func(t *testing.T, dir string)
		coverPkg, tags, testFlags, toolchain, env string
	}{
		{name: "prod file content", write: func(t *testing.T, dir string) {
			mustWrite(t, filepath.Join(dir, "x.go"), "package testmod\nfunc Add(a, b int) int { return b + a }\n")
		}},
		{name: "test file content", write: func(t *testing.T, dir string) {
			mustWrite(t, filepath.Join(dir, "x_test.go"), "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) { _ = 1 }\n")
		}},
		{name: "go.mod bytes", write: func(t *testing.T, dir string) {
			mustWrite(t, filepath.Join(dir, "go.mod"), "module testmod\n\ngo 1.27\n")
		}},
		{name: "go.sum bytes", write: func(t *testing.T, dir string) {
			mustWrite(t, filepath.Join(dir, "go.sum"), "h1:fakefakefake=\n")
		}},
		{name: "coverPkg", coverPkg: "testmod/sub"},
		{name: "tags", tags: "integration"},
		{name: "test flags", testFlags: "-short"},
		{name: "toolchain", toolchain: "go1.27"},
		{name: "env snapshot", env: "GOEXPERIMENT=loopvar|"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, base := baseline(t)
			if tc.write != nil {
				tc.write(t, dir)
			}
			got := hash(t, CoverageKeyInput{
				PkgDirs:     []string{dir},
				ProjectDir:  dir,
				CoverPkg:    cmp.Or(tc.coverPkg, baseCoverPkg),
				Tags:        tc.tags,
				TestFlags:   tc.testFlags,
				Toolchain:   cmp.Or(tc.toolchain, baseToolchain),
				EnvSnapshot: cmp.Or(tc.env, baseEnv),
			})
			if got == base {
				t.Errorf("hash unchanged after mutating %s", tc.name)
			}
		})
	}
}

func TestHashCoverageInputs_GoSumOptional(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	if err := os.Remove(filepath.Join(dir, "go.sum")); err != nil {
		t.Fatalf("rm go.sum: %v", err)
	}
	if _, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{
		PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env",
	}); err != nil {
		t.Errorf("hash with missing go.sum should succeed, got: %v", err)
	}
}

func TestHashCoverageInputs_MissingGoModFails(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	if err := os.Remove(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatalf("rm go.mod: %v", err)
	}
	_, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{
		PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env",
	})
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("err = %v, want fs.ErrNotExist mentioning go.mod", err)
	}
}

func TestHashCoverageInputs_MissingPkgDirFails(t *testing.T) {
	dir, _ := setupCoverageProject(t)
	_, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{
		PkgDirs: []string{filepath.Join(dir, "no-such-pkg")}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env",
	})
	if err == nil {
		t.Fatal("expected error for missing pkgDir")
	}
}

func TestHashCoverageInputs_UnreadableProdFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file-mode permissions")
	}
	dir, pkg := setupCoverageProject(t)
	bad := filepath.Join(pkg, "x.go")
	if err := os.Chmod(bad, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	defer func() { _ = os.Chmod(bad, 0o644) }()

	_, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{
		PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env",
	})
	if err == nil {
		t.Fatal("expected error from unreadable .go file")
	}
}

func TestHashCoverageInputs_IgnoresSubdirs(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	in := CoverageKeyInput{PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env"}
	base, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if err := os.Mkdir(filepath.Join(pkg, "vendor_tools.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	after, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	if base != after {
		t.Errorf("subdir name leaked into hash: base=%s after=%s", base, after)
	}
}

func TestHashCoverageInputs_SortStableAcrossPkgDirOrder(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "go.mod"), "module testmod\n\ngo 1.26\n")
	mustWrite(t, filepath.Join(root, "go.sum"), "")
	pkgA := filepath.Join(root, "a")
	pkgB := filepath.Join(root, "b")
	for _, d := range []string{pkgA, pkgB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(pkgA, "alpha.go"), "package a\n")
	mustWrite(t, filepath.Join(pkgB, "beta.go"), "package b\n")

	hAB, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{PkgDirs: []string{pkgA, pkgB}, ProjectDir: root, Toolchain: "tc", EnvSnapshot: "env"})
	if err != nil {
		t.Fatalf("AB: %v", err)
	}
	hBA, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{PkgDirs: []string{pkgB, pkgA}, ProjectDir: root, Toolchain: "tc", EnvSnapshot: "env"})
	if err != nil {
		t.Fatalf("BA: %v", err)
	}
	if hAB != hBA {
		t.Errorf("hash depends on pkgDir order: AB=%s BA=%s", hAB, hBA)
	}
}

func TestHashCoverageInputs_DeduplicatesPkgDirs(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	other := filepath.Join(dir, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(other, "z.go"), "package other\n")

	hashDirs := func(dirs ...string) string {
		t.Helper()
		v, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{PkgDirs: dirs, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env"})
		if err != nil {
			t.Fatalf("hash(%v): %v", dirs, err)
		}
		return v
	}

	if once, twice := hashDirs(pkg), hashDirs(pkg, pkg); once != twice {
		t.Errorf("duplicate pkgDirs not deduped: once=%s twice=%s", once, twice)
	}
	if canonical, dupThenNew := hashDirs(pkg, other), hashDirs(pkg, pkg, other); canonical != dupThenNew {
		t.Errorf("dup followed by new pkgDir not handled: canonical=%s dupThenNew=%s", canonical, dupThenNew)
	}
}

func TestHashCoverageInputs_GoSumReadErrorSurfaced(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	if err := os.Remove(filepath.Join(dir, "go.sum")); err != nil {
		t.Fatalf("rm go.sum: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "go.sum"), 0o755); err != nil {
		t.Fatalf("mkdir go.sum: %v", err)
	}
	_, err := NewHasher(nil, Deps{}).HashCoverageInputs(CoverageKeyInput{
		PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env",
	})
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || !strings.Contains(err.Error(), "go.sum") {
		t.Errorf("err = %v, want wrapped *os.PathError mentioning go.sum", err)
	}
}

func TestHashCoverageInputs_IgnoresNonGoFiles(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	in := CoverageKeyInput{PkgDirs: []string{pkg}, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env"}
	base, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	mustWrite(t, filepath.Join(pkg, "README.md"), "hello")
	mustWrite(t, filepath.Join(pkg, "data.json"), `{"x": 1}`)
	after, err := NewHasher(nil, Deps{}).HashCoverageInputs(in)
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	if base != after {
		t.Errorf("non-.go files leaked into hash: base=%s after=%s", base, after)
	}
}

func TestHashPkgFiles_IncludesProdDeps(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	dep := filepath.Join(root, "dep")
	other := filepath.Join(root, "other")
	for _, d := range []string{target, dep, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(target, "a.go"), "package target\n")
	mustWrite(t, filepath.Join(dep, "dep.go"), "package dep\nconst V = 1\n")
	mustWrite(t, filepath.Join(dep, "dep_test.go"), "package dep\n")
	mustWrite(t, filepath.Join(dep, "data.txt"), "v1\n")
	mustWrite(t, filepath.Join(other, "other.go"), "package other\n")

	deps := Deps{
		ProdDeps:   map[string][]string{target: {dep}},
		EmbedFiles: map[string][]string{dep: {"data.txt"}},
	}
	hashWith := func() string {
		t.Helper()
		v, err := NewHasher(nil, deps).hashPkgFiles(target)
		if err != nil {
			t.Fatalf("hashPkgFiles: %v", err)
		}
		return v
	}

	base := hashWith()

	mustWrite(t, filepath.Join(other, "other.go"), "package other // edited\n")
	if hashWith() != base {
		t.Errorf("unrelated package edit changed pkg_hash")
	}

	mustWrite(t, filepath.Join(dep, "dep_test.go"), "package dep // edited\n")
	if hashWith() != base {
		t.Errorf("dep _test.go edit changed pkg_hash")
	}

	mustWrite(t, filepath.Join(dep, "dep.go"), "package dep\nconst V = 2\n")
	afterDep := hashWith()
	if afterDep == base {
		t.Error("dep.go edit did not change pkg_hash")
	}

	mustWrite(t, filepath.Join(dep, "data.txt"), "v2\n")
	if hashWith() == afterDep {
		t.Error("dep embedded file edit did not change pkg_hash")
	}
}

func TestHashPkgTests_OwnDepsForeignAndExclusions(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	ownDep := filepath.Join(root, "owndep")
	foreign := filepath.Join(root, "foreign")
	midDep := filepath.Join(root, "middep")
	for _, d := range []string{pkg, ownDep, foreign, midDep} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(pkg, "a_test.go"), "package pkg\n")
	mustWrite(t, filepath.Join(pkg, "m.go"), "package pkg\nconst M = 1\n")
	mustWrite(t, filepath.Join(pkg, "z_test.go"), "package pkg\n// z\n")
	mustWrite(t, filepath.Join(pkg, "own.txt"), "own1\n")

	mustWrite(t, filepath.Join(ownDep, "dep.go"), "package owndep\nconst D = 1\n")
	mustWrite(t, filepath.Join(ownDep, "dep_test.go"), "package owndep\n")
	mustWrite(t, filepath.Join(ownDep, "d.txt"), "d1\n")

	mustWrite(t, filepath.Join(foreign, "f.go"), "package foreign\nconst F = 1\n")
	mustWrite(t, filepath.Join(foreign, "f_test.go"), "package foreign\n// ft1\n")
	mustWrite(t, filepath.Join(foreign, "f.txt"), "f1\n")

	mustWrite(t, filepath.Join(midDep, "mid.go"), "package middep\nconst Mid = 1\n")
	mustWrite(t, filepath.Join(midDep, "mid_test.go"), "package middep\n")
	mustWrite(t, filepath.Join(midDep, "m.txt"), "m1\n")

	// Intentionally include pkg inside ForeignSuites[pkg] and inside
	// TestDeps[foreign] to verify pkg's own production files and embeds are
	// always excluded from tests_hash.
	deps := Deps{
		TestDeps: map[string][]string{
			pkg:     {ownDep},
			foreign: {pkg, midDep},
		},
		ForeignSuites: map[string][]string{
			pkg: {pkg, foreign},
		},
		EmbedFiles: map[string][]string{
			pkg:     {"own.txt"},
			ownDep:  {"d.txt"},
			foreign: {"f.txt"},
			midDep:  {"m.txt"},
		},
	}

	base := mustTestsHash(t, pkg, deps)

	// Own prod .go, own embed, and dependency _test.go must NOT affect tests_hash.
	mustWrite(t, filepath.Join(pkg, "m.go"), "package pkg\nconst M = 2\n")
	mustWrite(t, filepath.Join(pkg, "own.txt"), "own2\n")
	mustWrite(t, filepath.Join(ownDep, "dep_test.go"), "package owndep // edited\n")
	mustWrite(t, filepath.Join(midDep, "mid_test.go"), "package middep // edited\n")
	if mustTestsHash(t, pkg, deps) != base {
		t.Errorf("own prod/embed or dep _test.go edit changed tests_hash")
	}

	// Each relevant file/embed edit must change tests_hash.
	edits := []struct {
		name, path, content string
	}{
		{"own test file", filepath.Join(pkg, "z_test.go"), "package pkg\n// z2\n"},
		{"own test dep prod", filepath.Join(ownDep, "dep.go"), "package owndep\nconst D = 2\n"},
		{"own test dep embed", filepath.Join(ownDep, "d.txt"), "d2\n"},
		{"foreign suite prod", filepath.Join(foreign, "f.go"), "package foreign\nconst F = 2\n"},
		{"foreign suite test", filepath.Join(foreign, "f_test.go"), "package foreign\n// ft2\n"},
		{"foreign suite embed", filepath.Join(foreign, "f.txt"), "f2\n"},
		{"foreign test dep prod", filepath.Join(midDep, "mid.go"), "package middep\nconst Mid = 2\n"},
		{"foreign test dep embed", filepath.Join(midDep, "m.txt"), "m2\n"},
	}
	prev := base
	for _, tc := range edits {
		mustWrite(t, tc.path, tc.content)
		got := mustTestsHash(t, pkg, deps)
		if got == prev {
			t.Errorf("%s edit did not change tests_hash", tc.name)
		}
		prev = got
	}
}

func TestHashPkgTests_ErrorsPropagate(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	if err := os.Mkdir(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(pkg, "a_test.go"), "package pkg\n")

	missing := filepath.Join(root, "missing")
	cases := []struct {
		name   string
		pkgDir string
		deps   Deps
	}{
		{"missing own pkgDir", missing, Deps{}},
		{"missing foreign suite", pkg, Deps{ForeignSuites: map[string][]string{pkg: {missing}}}},
		{"missing test dep", pkg, Deps{TestDeps: map[string][]string{pkg: {missing}}}},
		{"missing dep embed", pkg, Deps{
			TestDeps:   map[string][]string{pkg: {root}},
			EmbedFiles: map[string][]string{root: {"gone.txt"}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewHasher(nil, tc.deps).hashPkgTests(tc.pkgDir); err == nil {
				t.Errorf("hashPkgTests succeeded for %s, want error", tc.name)
			}
		})
	}

	// Unreadable test file (broken symlink) inside pkg propagates error.
	badPkg := filepath.Join(root, "badpkg")
	if err := os.Mkdir(badPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "nope.go"), filepath.Join(badPkg, "broken_test.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewHasher(nil, Deps{}).hashPkgTests(badPkg); err == nil {
		t.Error("expected error for broken test symlink")
	}
}

func TestHashCoverageInputs_IncludesExternalDeps(t *testing.T) {
	dir, pkg := setupCoverageProject(t)
	dep := filepath.Join(dir, "dep")
	testDep := filepath.Join(dir, "testdep")
	for _, d := range []string{dep, testDep} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(dep, "dep.go"), "package dep\nconst V = 1\n")
	mustWrite(t, filepath.Join(dep, "dep_test.go"), "package dep\n")
	mustWrite(t, filepath.Join(dep, "data.txt"), "v1\n")
	mustWrite(t, filepath.Join(testDep, "helper.go"), "package testdep\nconst H = 1\n")

	hashKey := func(pkgDirs []string, deps Deps) (string, error) {
		return NewHasher(nil, deps).HashCoverageInputs(CoverageKeyInput{
			PkgDirs: pkgDirs, ProjectDir: dir, Toolchain: "tc", EnvSnapshot: "env",
		})
	}

	deps := Deps{
		ProdDeps:   map[string][]string{pkg: {dep}},
		TestDeps:   map[string][]string{pkg: {testDep}},
		EmbedFiles: map[string][]string{dep: {"data.txt"}},
	}

	base, err := hashKey([]string{pkg}, deps)
	if err != nil {
		t.Fatalf("base: %v", err)
	}

	// dep_test.go must NOT change the coverage key when dep is external.
	mustWrite(t, filepath.Join(dep, "dep_test.go"), "package dep // edited\n")
	if got, err := hashKey([]string{pkg}, deps); err != nil || got != base {
		t.Fatalf("dep_test.go edit changed coverage key: err=%v", err)
	}

	mustWrite(t, filepath.Join(dep, "dep.go"), "package dep\nconst V = 2\n")
	afterProd, err := hashKey([]string{pkg}, deps)
	if err != nil || afterProd == base {
		t.Fatalf("dep.go edit did not change coverage key: err=%v", err)
	}

	mustWrite(t, filepath.Join(testDep, "helper.go"), "package testdep\nconst H = 2\n")
	afterTestDep, err := hashKey([]string{pkg}, deps)
	if err != nil || afterTestDep == afterProd {
		t.Fatalf("testdep helper.go edit did not change coverage key: err=%v", err)
	}

	mustWrite(t, filepath.Join(dep, "data.txt"), "v2\n")
	if afterEmbed, err := hashKey([]string{pkg}, deps); err != nil || afterEmbed == afterTestDep {
		t.Fatalf("dep embedded file edit did not change coverage key: err=%v", err)
	}

	// Dep already in pkgDirs must not be double-hashed under dep:.
	bothNoDeps, err := hashKey([]string{pkg, dep}, Deps{EmbedFiles: deps.EmbedFiles})
	if err != nil {
		t.Fatalf("bothNoDeps: %v", err)
	}
	bothWithDeps, err := hashKey([]string{pkg, dep}, Deps{ProdDeps: deps.ProdDeps, EmbedFiles: deps.EmbedFiles})
	if err != nil {
		t.Fatalf("bothWithDeps: %v", err)
	}
	if bothWithDeps != bothNoDeps {
		t.Errorf("dep already in pkgDirs was double-hashed")
	}

	// Missing dep dir propagates error.
	if _, err := hashKey([]string{pkg}, Deps{ProdDeps: map[string][]string{pkg: {filepath.Join(dir, "missing")}}}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}

	// Unreadable file inside dep dir propagates error.
	badDep := filepath.Join(dir, "baddep")
	if err := os.Mkdir(badDep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "nope.go"), filepath.Join(badDep, "broken.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := hashKey([]string{pkg}, Deps{ProdDeps: map[string][]string{pkg: {badDep}}}); err == nil {
		t.Error("expected error for unreadable dep file")
	}
}
