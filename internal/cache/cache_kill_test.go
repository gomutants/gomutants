package cache

// Mutation-killing and edge-case tests complementing cache_test.go.

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/mutator"
)

func TestHasher_File_MemoizesSrcCacheResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.go")
	src := map[string][]byte{p: []byte("v1")}
	h := NewHasher(src, Deps{})

	first, err := h.file(p)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	src[p] = []byte("v2")
	second, err := h.file(p)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if first != second {
		t.Fatalf("memoization not in effect: %s vs %s", first, second)
	}
}

func TestHasher_File_MemoizesDiskResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.go")
	mustWrite(t, p, "v1")

	h := NewHasher(nil, Deps{})
	first, err := h.file(p)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	mustWrite(t, p, "v2")
	second, err := h.file(p)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if first != second {
		t.Fatalf("memoization not in effect: %s vs %s", first, second)
	}
}

func TestWriteFileHashes_OrderDedupAndBasenameFraming(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, "a")
	dirB := filepath.Join(root, "b")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a := filepath.Join(dirA, "alpha.go")
	b := filepath.Join(dirB, "beta.go")
	c := filepath.Join(dirA, "gamma.go")
	mustWrite(t, a, "package x\n")
	mustWrite(t, b, "package x\n")
	mustWrite(t, c, "package x\n// c\n")

	render := func(paths ...string) string {
		t.Helper()
		var buf bytes.Buffer
		if err := NewHasher(nil, Deps{}).writeFileHashes(&buf, "p:", paths); err != nil {
			t.Fatalf("writeFileHashes(%v): %v", paths, err)
		}
		return buf.String()
	}

	want := render(a, b, c)
	if got := render(c, b, a, b); got != want {
		t.Errorf("order/dedup mismatch:\n got=%s\nwant=%s", got, want)
	}
	if render(a) == render(b) {
		t.Errorf("identical content with different basenames hashed identically")
	}
}

func TestLookup_ContinueAdvancesAcrossSkippedMutants(t *testing.T) {
	dir := t.TempDir()
	prodPath := filepath.Join(dir, "x.go")
	testPath := filepath.Join(dir, "x_test.go")
	mustWrite(t, prodPath, "package x\n")
	mustWrite(t, testPath, "package x\n")

	pkgHash := mustPkgHash(t, dir)
	testsHash := mustTestsHash(t, dir, Deps{})

	goodEntry := Entry{
		entryKey: entryKey{RelFile: "x.go", Line: 2, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
		PkgHash:  pkgHash, TestsHash: testsHash, Status: "KILLED",
	}
	mkPending := func(line int) mutator.Mutant {
		return mutator.Mutant{
			ID: line, Type: mutator.ArithmeticBase,
			File: prodPath, RelFile: "x.go", Line: line, Col: 1,
			Original: "+", Replacement: "-", Status: mutator.StatusPending,
		}
	}

	t.Run("non-pending precedes hit", func(t *testing.T) {
		c := &Cache{Entries: []Entry{goodEntry}}
		mutants := []mutator.Mutant{
			{ID: 1, Type: mutator.ArithmeticBase, File: prodPath, RelFile: "x.go",
				Line: 1, Col: 1, Original: "+", Replacement: "-", Status: mutator.StatusNotCovered},
			mkPending(2),
		}
		if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 1 {
			t.Errorf("hits=%d, want 1", hits)
		}
	})

	t.Run("unknown-key precedes hit", func(t *testing.T) {
		c := &Cache{Entries: []Entry{goodEntry}}
		mutants := []mutator.Mutant{mkPending(1), mkPending(2)}
		if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 1 {
			t.Errorf("hits=%d, want 1", hits)
		}
	})

	blocker := func(pkg, tests, status string) Entry {
		return Entry{
			entryKey: entryKey{RelFile: "x.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  pkg, TestsHash: tests, Status: status,
		}
	}
	skips := []struct {
		name  string
		entry Entry
	}{
		{"non-reusable status", blocker(pkgHash, testsHash, "PENDING")},
		{"pkg-hash mismatch", blocker("stale-pkg", testsHash, "KILLED")},
		{"tests-hash mismatch", blocker(pkgHash, "stale-tests", "KILLED")},
	}
	for _, tc := range skips {
		t.Run(tc.name+" precedes hit", func(t *testing.T) {
			c := &Cache{Entries: []Entry{tc.entry, goodEntry}}
			mutants := []mutator.Mutant{mkPending(1), mkPending(2)}
			if hits := c.Lookup(mutants, NewHasher(nil, Deps{})); hits != 1 {
				t.Errorf("hits=%d, want 1 after %s", hits, tc.name)
			}
		})
	}
}

func TestLookup_HashErrorsAreMisses(t *testing.T) {
	t.Run("pkg hash error", func(t *testing.T) {
		prodPath := filepath.Join(t.TempDir(), "no-such-dir", "x.go")
		h := NewHasher(map[string][]byte{prodPath: []byte("package x\n")}, Deps{})
		c := &Cache{Entries: []Entry{{
			entryKey: entryKey{RelFile: "x.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  "", TestsHash: "", Status: mutator.StatusNotViable.String(),
		}}}
		mutants := []mutator.Mutant{{
			ID: 1, Type: mutator.ArithmeticBase, File: prodPath, RelFile: "x.go",
			Line: 1, Col: 1, Original: "+", Replacement: "-", Status: mutator.StatusPending,
		}}
		if hits := c.Lookup(mutants, h); hits != 0 {
			t.Errorf("hits=%d, want 0 when hashPkgFiles fails", hits)
		}
	})

	t.Run("tests hash error", func(t *testing.T) {
		root := t.TempDir()
		pkg := filepath.Join(root, "pkg")
		if err := os.Mkdir(pkg, 0o755); err != nil {
			t.Fatal(err)
		}
		prodPath := filepath.Join(pkg, "x.go")
		mustWrite(t, prodPath, "package pkg\n")

		// Missing foreign suite makes hashPkgTests fail while hashPkgFiles succeeds.
		h := NewHasher(nil, Deps{ForeignSuites: map[string][]string{pkg: {filepath.Join(root, "gone")}}})
		c := &Cache{Entries: []Entry{{
			entryKey: entryKey{RelFile: "pkg/x.go", Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  mustPkgHash(t, pkg), TestsHash: "", Status: mutator.StatusKilled.String(),
		}}}
		mutants := []mutator.Mutant{{
			ID: 1, Type: mutator.ArithmeticBase, File: prodPath, RelFile: "pkg/x.go",
			Line: 1, Col: 1, Original: "+", Replacement: "-", Status: mutator.StatusPending,
		}}
		if hits := c.Lookup(mutants, h); hits != 0 {
			t.Errorf("hits=%d, want 0 when hashPkgTests fails", hits)
		}
	})
}

func TestUpdate_ContinueAdvancesAcrossSkippedEntries(t *testing.T) {
	root := t.TempDir()
	dirIntact := filepath.Join(root, "intact")
	if err := os.Mkdir(dirIntact, 0o755); err != nil {
		t.Fatal(err)
	}
	intact := filepath.Join(dirIntact, "intact.go")
	mustWrite(t, intact, "package intact\n")
	intactPkgHash := mustPkgHash(t, dirIntact)
	relIntact := filepath.Join("intact", "intact.go")

	t.Run("missing-dir precedes intact entry", func(t *testing.T) {
		c := &Cache{Entries: []Entry{
			{
				entryKey: entryKey{RelFile: filepath.Join("gone", "x.go"), Line: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  "stale", Status: "KILLED",
			},
			{
				entryKey: entryKey{RelFile: relIntact, Line: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  intactPkgHash, Status: "KILLED",
			},
		}}
		c.Update(nil, NewHasher(nil, Deps{}), root)
		if len(c.Entries) != 1 || c.Entries[0].RelFile != relIntact {
			t.Errorf("entries=%+v, want only %s", c.Entries, relIntact)
		}
	})

	t.Run("hash-mismatch precedes intact entry", func(t *testing.T) {
		dirStale := filepath.Join(root, "stale")
		if err := os.Mkdir(dirStale, 0o755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(dirStale, "s.go"), "package stale\n")
		c := &Cache{Entries: []Entry{
			{
				entryKey: entryKey{RelFile: filepath.Join("stale", "s.go"), Line: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  "old-hash", Status: "KILLED",
			},
			{
				entryKey: entryKey{RelFile: relIntact, Line: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  intactPkgHash, Status: "KILLED",
			},
		}}
		c.Update(nil, NewHasher(nil, Deps{}), root)
		if len(c.Entries) != 1 || c.Entries[0].RelFile != relIntact {
			t.Errorf("entries=%+v, want only %s", c.Entries, relIntact)
		}
	})

	t.Run("overwritten precedes intact entry", func(t *testing.T) {
		c := &Cache{Entries: []Entry{
			{
				entryKey: entryKey{RelFile: relIntact, Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
				PkgHash:  intactPkgHash, Status: "LIVED",
			},
			{
				entryKey: entryKey{RelFile: relIntact, Line: 99, Col: 1, Type: "ARITHMETIC_BASE", Original: "*", Replacement: "/"},
				PkgHash:  intactPkgHash, Status: "KILLED",
			},
		}}
		mutants := []mutator.Mutant{{
			ID: 1, Type: mutator.ArithmeticBase,
			File: intact, RelFile: relIntact, Line: 1, Col: 1,
			Original: "+", Replacement: "-",
			Status: mutator.StatusKilled, Duration: time.Millisecond,
		}}
		c.Update(mutants, NewHasher(nil, Deps{}), root)
		var sawLine1Killed, sawLine99 bool
		for _, e := range c.Entries {
			if e.Line == 1 && e.Status == "KILLED" {
				sawLine1Killed = true
			}
			if e.Line == 99 {
				sawLine99 = true
			}
		}
		if !sawLine1Killed || !sawLine99 {
			t.Errorf("entries=%+v, want line=1 KILLED and line=99 carried over", c.Entries)
		}
	})
}

func TestUpdate_SkipsRunMutantWhenPkgOrTestsHashFails(t *testing.T) {
	root := t.TempDir()
	goodDir := filepath.Join(root, "good")
	badTestsDir := filepath.Join(root, "badtests")
	for _, d := range []string{goodDir, badTestsDir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	goodPath := filepath.Join(goodDir, "good.go")
	badTestsPath := filepath.Join(badTestsDir, "x.go")
	mustWrite(t, goodPath, "package good\n")
	mustWrite(t, badTestsPath, "package badtests\n")

	missingDirPath := filepath.Join(root, "no-such-dir", "x.go")
	h := NewHasher(
		map[string][]byte{missingDirPath: []byte("package x\n")},
		Deps{ForeignSuites: map[string][]string{badTestsDir: {filepath.Join(root, "missing-foreign")}}},
	)

	c := &Cache{SchemaVersion: SchemaVersion, GoModule: testModule, ToolVersion: testVersion}
	mutants := []mutator.Mutant{
		{
			ID: 1, Type: mutator.ArithmeticBase,
			File: missingDirPath, RelFile: filepath.Join("no-such-dir", "x.go"),
			Line: 1, Col: 1, Original: "+", Replacement: "-", Status: mutator.StatusNotViable,
		},
		{
			ID: 2, Type: mutator.ArithmeticBase,
			File: badTestsPath, RelFile: filepath.Join("badtests", "x.go"),
			Line: 1, Col: 1, Original: "+", Replacement: "-", Status: mutator.StatusKilled,
		},
		{
			ID: 3, Type: mutator.ArithmeticBase,
			File: goodPath, RelFile: filepath.Join("good", "good.go"),
			Line: 2, Col: 1, Original: "*", Replacement: "/", Status: mutator.StatusKilled, Duration: time.Millisecond,
		},
	}

	c.Update(mutants, h, root)

	relGood := filepath.Join("good", "good.go")
	if len(c.Entries) != 1 || c.Entries[0].RelFile != relGood {
		t.Errorf("entries=%+v, want only %s — failed pkg/tests hashes must skip and continue", c.Entries, relGood)
	}
}

func TestUpdate_SortPrecedence(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "x.go"), "package x\n")
	mustWrite(t, filepath.Join(root, "y.go"), "package y\n")
	pkgHash := mustPkgHash(t, root)

	mk := func(rel string, line, col, off int, typ, orig, repl string) Entry {
		return Entry{
			entryKey: entryKey{RelFile: rel, Line: line, Col: col, StartOffset: off, Type: typ, Original: orig, Replacement: repl},
			PkgHash:  pkgHash, Status: "KILLED",
		}
	}

	c := &Cache{
		Entries: []Entry{
			mk("x.go", 1, 1, 0, "ARITHMETIC_BASE", "+", "-"),
			mk("x.go", 1, 1, 0, "ARITHMETIC_BASE", "+", "*"),
			mk("x.go", 1, 1, 0, "ARITHMETIC_BASE", "*", "+"),
			mk("x.go", 1, 1, 0, "BRANCH_IF", "+", "-"),
			mk("x.go", 1, 1, 1, "ARITHMETIC_BASE", "+", "-"),
			mk("x.go", 1, 2, 0, "ARITHMETIC_BASE", "+", "-"),
			mk("x.go", 2, 1, 0, "ARITHMETIC_BASE", "+", "-"),
			mk("y.go", 0, 0, 0, "ARITHMETIC_BASE", "+", "-"),
		},
	}

	c.Update(nil, NewHasher(nil, Deps{}), root)

	want := []entryKey{
		{"x.go", 1, 1, "ARITHMETIC_BASE", 0, "*", "+"},
		{"x.go", 1, 1, "ARITHMETIC_BASE", 0, "+", "*"},
		{"x.go", 1, 1, "ARITHMETIC_BASE", 0, "+", "-"},
		{"x.go", 1, 1, "BRANCH_IF", 0, "+", "-"},
		{"x.go", 1, 1, "ARITHMETIC_BASE", 1, "+", "-"},
		{"x.go", 1, 2, "ARITHMETIC_BASE", 0, "+", "-"},
		{"x.go", 2, 1, "ARITHMETIC_BASE", 0, "+", "-"},
		{"y.go", 0, 0, "ARITHMETIC_BASE", 0, "+", "-"},
	}
	if len(c.Entries) != len(want) {
		t.Fatalf("got %d entries, want %d", len(c.Entries), len(want))
	}
	for i, w := range want {
		if c.Entries[i].entryKey != w {
			t.Errorf("position %d: got %+v, want %+v", i, c.Entries[i].entryKey, w)
		}
	}
}

func TestUpdate_NilCacheReturnsEarly(t *testing.T) {
	var c *Cache
	c.Update(nil, NewHasher(nil, Deps{}), t.TempDir())
}

func TestSave_ErrorPaths(t *testing.T) {
	t.Run("parent mkdir fails when ancestor is regular file", func(t *testing.T) {
		root := t.TempDir()
		blocker := filepath.Join(root, "file")
		mustWrite(t, blocker, "not a dir")
		err := Save(&Cache{SchemaVersion: SchemaVersion}, filepath.Join(blocker, "sub", "cache.json"))
		var pathErr *os.PathError
		if !errors.As(err, &pathErr) || pathErr.Op != "mkdir" {
			t.Fatalf("got err=%v, want *os.PathError with Op=mkdir", err)
		}
	})

	t.Run("create temp fails in read-only directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if err := Save(&Cache{SchemaVersion: SchemaVersion}, filepath.Join(dir, "cache.json")); err == nil {
			t.Fatal("expected error from CreateTemp in read-only dir")
		}
	})

	t.Run("rename fails when target is a non-empty directory and cleans up temp file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "cache.json")
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(target, "keep"), "x")

		if err := Save(&Cache{SchemaVersion: SchemaVersion}, target); err == nil {
			t.Fatal("expected error renaming file over non-empty directory")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "cache.json" {
			t.Errorf("temp file leaked after rename failure: %v", entries)
		}
	})
}

func TestHashPkgFiles_SkipsTestFilesAndKeepsGoing(t *testing.T) {
	withTests := t.TempDir()
	mustWrite(t, filepath.Join(withTests, "a.go"), "package x\n")
	mustWrite(t, filepath.Join(withTests, "a_test.go"), "package x\n// a test\n")
	mustWrite(t, filepath.Join(withTests, "z.go"), "package x\n// z\n")

	withoutTests := t.TempDir()
	mustWrite(t, filepath.Join(withoutTests, "a.go"), "package x\n")
	mustWrite(t, filepath.Join(withoutTests, "z.go"), "package x\n// z\n")

	if got, want := mustPkgHash(t, withTests), mustPkgHash(t, withoutTests); got != want {
		t.Errorf("pkg hash differs with _test.go present: %s != %s", got, want)
	}
}

func TestHashPkgTests_SkipsProdFilesAndKeepsGoing(t *testing.T) {
	withProd := t.TempDir()
	mustWrite(t, filepath.Join(withProd, "a_test.go"), "package x\n")
	mustWrite(t, filepath.Join(withProd, "m.go"), "package x\n// prod\n")
	mustWrite(t, filepath.Join(withProd, "z_test.go"), "package x\n// z\n")

	withoutProd := t.TempDir()
	mustWrite(t, filepath.Join(withoutProd, "a_test.go"), "package x\n")
	mustWrite(t, filepath.Join(withoutProd, "z_test.go"), "package x\n// z\n")

	if got, want := mustTestsHash(t, withProd, Deps{}), mustTestsHash(t, withoutProd, Deps{}); got != want {
		t.Errorf("tests hash differs with prod .go present: %s != %s", got, want)
	}
}

func TestHashPkgFiles_SiblingContentChangesHash(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.go"), "package x\n")
	mustWrite(t, filepath.Join(dir, "b.go"), "package x\n\nconst Offset = 5\n")
	before := mustPkgHash(t, dir)

	mustWrite(t, filepath.Join(dir, "b.go"), "package x\n\nconst Offset = 0\n")
	if before == mustPkgHash(t, dir) {
		t.Error("editing a sibling file left the package hash unchanged")
	}
}

func TestHashPkgFiles_ErrorsPropagate(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	if _, err := NewHasher(nil, Deps{}).hashPkgFiles(missing); err == nil {
		t.Fatal("expected error for missing directory")
	}

	if os.Geteuid() != 0 {
		dir := t.TempDir()
		bad := filepath.Join(dir, "a.go")
		mustWrite(t, bad, "package x\n")
		if err := os.Chmod(bad, 0o000); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(bad, 0o644) }()
		if _, err := NewHasher(nil, Deps{}).hashPkgFiles(dir); err == nil {
			t.Fatal("expected error from unreadable .go file")
		}
	}
}

func TestHashPkgFilesAndTests_MemoizePerDirectory(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.go"), "package x\n")
	mustWrite(t, filepath.Join(dir, "a_test.go"), "package x\n")

	h := NewHasher(nil, Deps{})
	pkg1, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	tests1, err := h.hashPkgTests(dir)
	if err != nil {
		t.Fatal(err)
	}

	mustWrite(t, filepath.Join(dir, "b.go"), "package x\n// added\n")
	mustWrite(t, filepath.Join(dir, "b_test.go"), "package x\n// added\n")

	pkg2, err := h.hashPkgFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	tests2, err := h.hashPkgTests(dir)
	if err != nil {
		t.Fatal(err)
	}
	if pkg2 != pkg1 || len(h.pkgHashes) != 1 {
		t.Errorf("hashPkgFiles not memoized: %s vs %s (len=%d)", pkg1, pkg2, len(h.pkgHashes))
	}
	if tests2 != tests1 || len(h.testHashes) != 1 {
		t.Errorf("hashPkgTests not memoized: %s vs %s (len=%d)", tests1, tests2, len(h.testHashes))
	}
}

func embedDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.go"), "package x\n")
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		mustWrite(t, p, body)
	}
	return dir
}

func embedHash(t *testing.T, dir string, embeds []string) string {
	t.Helper()
	v, err := NewHasher(nil, Deps{EmbedFiles: map[string][]string{dir: embeds}}).hashPkgFiles(dir)
	if err != nil {
		t.Fatalf("hashPkgFiles(%s): %v", dir, err)
	}
	return v
}

func TestHashPkgFiles_EmbedBehavior(t *testing.T) {
	t.Run("content changes hash", func(t *testing.T) {
		dir := embedDir(t, map[string]string{"data/schema.json": `{"max":5}`})
		before := embedHash(t, dir, []string{"data/schema.json"})
		mustWrite(t, filepath.Join(dir, "data", "schema.json"), `{"max":9}`)
		if embedHash(t, dir, []string{"data/schema.json"}) == before {
			t.Error("pkg_hash unchanged after embedded file edit")
		}
	})

	t.Run("embeds are optional", func(t *testing.T) {
		dir := embedDir(t, map[string]string{"data/schema.json": `{"max":5}`})
		plain := mustPkgHash(t, dir)
		declaredEmpty := embedHash(t, dir, nil)
		otherDir, err := NewHasher(nil, Deps{EmbedFiles: map[string][]string{"/some/other/pkg": {"x.json"}}}).hashPkgFiles(dir)
		if err != nil {
			t.Fatal(err)
		}
		if plain != declaredEmpty || plain != otherDir {
			t.Errorf("hashes diverged with no embeds in play")
		}
		mustWrite(t, filepath.Join(dir, "data", "schema.json"), `{"max":9}`)
		if mustPkgHash(t, dir) != plain {
			t.Error("undeclared file changed pkg_hash")
		}
	})

	t.Run("framing uses relative path", func(t *testing.T) {
		inA := embedDir(t, map[string]string{"data/a/x.json": "same"})
		inB := embedDir(t, map[string]string{"data/b/x.json": "same"})
		if embedHash(t, inA, []string{"data/a/x.json"}) == embedHash(t, inB, []string{"data/b/x.json"}) {
			t.Error("same basename in different subdirectories hashed identically")
		}
	})

	t.Run("order and duplicate independent", func(t *testing.T) {
		dir := embedDir(t, map[string]string{"data/a.json": "1", "data/b.json": "2"})
		sorted := embedHash(t, dir, []string{"data/a.json", "data/b.json"})
		reversed := embedHash(t, dir, []string{"data/b.json", "data/a.json"})
		duped := embedHash(t, dir, []string{"data/b.json", "data/a.json", "data/b.json"})
		if sorted != reversed || sorted != duped {
			t.Errorf("order/dups changed hash: sorted=%s reversed=%s duped=%s", sorted, reversed, duped)
		}
	})

	t.Run("missing embed file errors", func(t *testing.T) {
		dir := embedDir(t, nil)
		if _, err := NewHasher(nil, Deps{EmbedFiles: map[string][]string{dir: {"data/vanished.json"}}}).hashPkgFiles(dir); err == nil {
			t.Error("hashPkgFiles succeeded with missing embed input")
		}
	})
}

func coverHash(t *testing.T, dirs []string, projectDir string, embeds map[string][]string) string {
	t.Helper()
	v, err := NewHasher(nil, Deps{EmbedFiles: embeds}).HashCoverageInputs(CoverageKeyInput{
		PkgDirs: dirs, ProjectDir: projectDir, Toolchain: "go1.26", EnvSnapshot: "env",
	})
	if err != nil {
		t.Fatalf("HashCoverageInputs(%v): %v", dirs, err)
	}
	return v
}

func coverEmbedDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := embedDir(t, files)
	mustWrite(t, filepath.Join(dir, "go.mod"), "module testmod\n\ngo 1.26\n")
	return dir
}

func TestHashCoverageInputs_EmbedBehavior(t *testing.T) {
	t.Run("content changes key", func(t *testing.T) {
		dir := coverEmbedDir(t, map[string]string{"data/cases.json": `[1]`})
		embeds := map[string][]string{dir: {"data/cases.json"}}
		before := coverHash(t, []string{dir}, dir, embeds)
		mustWrite(t, filepath.Join(dir, "data", "cases.json"), `[1,2]`)
		if coverHash(t, []string{dir}, dir, embeds) == before {
			t.Error("coverage key unchanged after embedded file edit")
		}
	})

	t.Run("embeds are optional", func(t *testing.T) {
		dir := coverEmbedDir(t, map[string]string{"data/cases.json": `[1]`})
		plain := coverHash(t, []string{dir}, dir, nil)
		declaredEmpty := coverHash(t, []string{dir}, dir, map[string][]string{dir: nil})
		otherDir := coverHash(t, []string{dir}, dir, map[string][]string{"/some/other/pkg": {"x.json"}})
		if plain != declaredEmpty || plain != otherDir {
			t.Errorf("keys diverged with no embeds in play")
		}
		mustWrite(t, filepath.Join(dir, "data", "cases.json"), `[1,2]`)
		if coverHash(t, []string{dir}, dir, nil) != plain {
			t.Error("undeclared file changed coverage key")
		}
	})

	t.Run("across directories order and dup independent", func(t *testing.T) {
		root := coverEmbedDir(t, map[string]string{"data/a.json": "1"})
		other := embedDir(t, map[string]string{"data/b.json": "2"})
		embeds := map[string][]string{root: {"data/a.json"}, other: {"data/b.json"}}

		forward := coverHash(t, []string{root, other}, root, embeds)
		reversed := coverHash(t, []string{other, root}, root, embeds)
		duped := coverHash(t, []string{root, other, root, other}, root, embeds)
		if forward != reversed || forward != duped {
			t.Errorf("order/dup changed key: forward=%s reversed=%s duped=%s", forward, reversed, duped)
		}

		onlyRoot := coverHash(t, []string{root, other}, root, map[string][]string{root: {"data/a.json"}})
		onlyOther := coverHash(t, []string{root, other}, root, map[string][]string{other: {"data/b.json"}})
		if forward == onlyRoot || forward == onlyOther {
			t.Error("dropping a directory's embed declaration left the key unchanged")
		}
	})

	t.Run("missing embed file unwraps to ErrNotExist", func(t *testing.T) {
		dir := coverEmbedDir(t, nil)
		_, err := NewHasher(nil, Deps{EmbedFiles: map[string][]string{dir: {"data/vanished.json"}}}).HashCoverageInputs(CoverageKeyInput{
			PkgDirs: []string{dir}, ProjectDir: dir, Toolchain: "go1.26", EnvSnapshot: "env",
		})
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("err = %v, want fs.ErrNotExist", err)
		}
	})
}

func TestUpdate_CarryOverGoneVsUnreadable(t *testing.T) {
	carryOver := func(t *testing.T, relFile, pkgHash, root string) bool {
		t.Helper()
		c := &Cache{Entries: []Entry{{
			entryKey: entryKey{RelFile: relFile, Line: 1, Col: 1, Type: "ARITHMETIC_BASE", Original: "+", Replacement: "-"},
			PkgHash:  pkgHash, Status: mutator.StatusKilled.String(),
		}}}
		c.Update(nil, NewHasher(nil, Deps{}), root)
		return len(c.Entries) == 1
	}

	t.Run("drops entry when file deleted in existing dir", func(t *testing.T) {
		root := t.TempDir()
		if carryOver(t, "gone.go", "abc123", root) {
			t.Error("entry for deleted file was carried over")
		}
	})

	t.Run("drops entry when package dir deleted even with empty pkgHash", func(t *testing.T) {
		root := t.TempDir()
		if carryOver(t, filepath.Join("no-such-dir", "x.go"), "", root) {
			t.Error("entry whose package dir is gone was carried over")
		}
	})

	t.Run("keeps entry when package dir is unreadable (ENOTDIR)", func(t *testing.T) {
		root := t.TempDir()
		mustWrite(t, filepath.Join(root, "pkg"), "not a directory\n")
		if !carryOver(t, filepath.Join("pkg", "x.go"), "def456", root) {
			t.Error("entry was dropped over unreadable (not missing) package directory")
		}
	})
}
