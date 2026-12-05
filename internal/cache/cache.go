// Package cache implements incremental mutation analysis: per-mutant outcomes
// are persisted keyed by content hashes of the mutant's package production
// sources (including transitive local dependencies and //go:embed inputs) and
// the test suites that can exercise it.
//
// NOT_COVERED is never cached — coverage is re-evaluated every run so
// "no longer covered" reclassifications stay accurate.
package cache

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gomutants/gomutants/internal/mutator"
)

// SchemaVersion is the on-disk format version. Bump whenever Entry shape or
// any hashing algorithm changes so older cache files are silently discarded.
const SchemaVersion = 14

// Cache is the on-disk cache artifact.
type Cache struct {
	SchemaVersion   int     `json:"schema_version"`
	GoModule        string  `json:"go_module"`
	ToolVersion     string  `json:"tool_version"`
	BuildTags       string  `json:"build_tags,omitempty"`
	TestFlags       string  `json:"test_flags,omitempty"`
	GoToolchain     string  `json:"go_toolchain,omitempty"`
	CoverageKey     string  `json:"coverage_key,omitempty"`
	CoverageProfile string  `json:"coverage_profile,omitempty"`
	Entries         []Entry `json:"entries"`
}

type entryKey struct {
	RelFile     string `json:"rel_file"`
	Line        int    `json:"line"`
	Col         int    `json:"col"`
	Type        string `json:"type"`
	StartOffset int    `json:"start_offset"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
}

// Entry is one cached mutant outcome.
type Entry struct {
	entryKey
	PkgHash    string `json:"pkg_hash,omitempty"`
	TestsHash  string `json:"tests_hash"`
	Status     string `json:"status"`
	DurationMs int64  `json:"duration_ms"`
	Rechecked  bool   `json:"rechecked,omitempty"`
}

func mutantKey(m mutator.Mutant) entryKey {
	return entryKey{
		RelFile:     m.RelFile,
		Line:        m.Line,
		Col:         m.Col,
		Type:        string(m.Type),
		StartOffset: m.StartOffset,
		Original:    m.Original,
		Replacement: m.Replacement,
	}
}

// Deps holds per-package dependency and //go:embed metadata resolved once per
// run, all keyed by absolute package directory.
type Deps struct {
	ProdDeps      map[string][]string // pkgDir → transitive local production dependency dirs
	TestDeps      map[string][]string // pkgDir → transitive local test+prod dependency dirs
	EmbedFiles    map[string][]string // pkgDir → dir-relative //go:embed slash paths
	ForeignSuites map[string][]string // pkgDir → other package dirs whose tests can run pkgDir
}

// CoverageKeyInput bundles every input dimension that can change the coverage
// profile produced by `go test -coverprofile`.
type CoverageKeyInput struct {
	PkgDirs     []string
	ProjectDir  string
	CoverPkg    string
	Tags        string
	TestFlags   string
	Toolchain   string
	EnvSnapshot string
}

// Hasher memoizes file, package, and test-suite hashes within a single run.
// Not safe for concurrent use — the pipeline calls it sequentially.
type Hasher struct {
	files      map[string]string // absPath → hex sha256
	pkgHashes  map[string]string // pkgDir → hex sha256 of non-test .go + prodDeps + embeds
	testHashes map[string]string // pkgDir → hex sha256 of covering test inputs
	srcCache   map[string][]byte // optional in-memory production sources (from discover.PreReadFiles)
	deps       Deps
}

// NewHasher returns a per-run hasher backed by optional in-memory sources and
// package dependency metadata.
func NewHasher(srcCache map[string][]byte, deps Deps) *Hasher {
	return &Hasher{
		files:      make(map[string]string),
		pkgHashes:  make(map[string]string),
		testHashes: make(map[string]string),
		srcCache:   srcCache,
		deps:       deps,
	}
}

// SetSrcCache attaches the in-memory production source map frozen at discovery
// time. Non-test file memos from the earlier coverage-key calculation are
// dropped and pkg_hash is eagerly snapshotted for every directory in srcCache
// (so --run-mutant-id, which skips Lookup, still stamps the pre-run pkg_hash).
// Test-file memos are kept so mid-run test edits cannot poison verdicts
// measured on the pre-run tests.
func (h *Hasher) SetSrcCache(srcCache map[string][]byte) {
	h.srcCache = srcCache
	maps.DeleteFunc(h.files, func(p, _ string) bool {
		return !strings.HasSuffix(p, "_test.go")
	})
	for p := range srcCache {
		delete(h.pkgHashes, filepath.Dir(p))
	}
	for p := range srcCache {
		_, _ = h.hashPkgFiles(filepath.Dir(p))
	}
}

func hashFile(absPath string) (string, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (h *Hasher) file(absPath string) (string, error) {
	if v, ok := h.files[absPath]; ok {
		return v, nil
	}
	if data, ok := h.srcCache[absPath]; ok {
		sum := sha256.Sum256(data)
		v := hex.EncodeToString(sum[:])
		h.files[absPath] = v
		return v, nil
	}
	v, err := hashFile(absPath)
	if err != nil {
		return "", err
	}
	h.files[absPath] = v
	return v, nil
}

type goFileMode int

const (
	goFilesAll goFileMode = iota
	goFilesNonTest
	goFilesTestsOnly
)

// goFilesIn lists .go files directly inside dirs (non-recursive).
// Callers pass the result to writeFileHashes, which sorts and deduplicates.
func goFilesIn(dirs []string, mode goFileMode) ([]string, error) {
	var files []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") {
				continue
			}
			isTest := strings.HasSuffix(name, "_test.go")
			if (mode == goFilesNonTest && isTest) || (mode == goFilesTestsOnly && !isTest) {
				continue
			}
			files = append(files, filepath.Join(dir, name))
		}
	}
	return files, nil
}

// writeFileHashes writes length-prefixed basename+hash frames for paths
// (sorted and deduplicated) into w.
func (h *Hasher) writeFileHashes(w io.Writer, prefix string, paths []string) error {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	for _, p := range sorted {
		fileHex, err := h.file(p)
		if err != nil {
			return err
		}
		base := filepath.Base(p)
		fmt.Fprintf(w, "%s%d:%s|%s|", prefix, len(base), base, fileHex)
	}
	return nil
}

// writeEmbedHashes writes length-prefixed dir-relative-path+hash frames for
// every //go:embed input of pkgDirs (sorted and deduplicated) into w.
func (h *Hasher) writeEmbedHashes(w io.Writer, prefix string, pkgDirs []string) error {
	dirs := slices.Clone(pkgDirs)
	slices.Sort(dirs)
	for i, dir := range dirs {
		if i > 0 && dir == dirs[i-1] {
			continue
		}
		rels := slices.Clone(h.deps.EmbedFiles[dir])
		slices.Sort(rels)
		rels = slices.Compact(rels)
		for _, rel := range rels {
			fileHex, err := h.file(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "%s%d:%s|%s|", prefix, len(rel), rel, fileHex)
		}
	}
	return nil
}

// depDirsFor returns transitive local prod/test dependency directories of
// pkgDirs that are not already in pkgDirs.
func (h *Hasher) depDirsFor(pkgDirs []string) []string {
	inPkg := make(map[string]struct{}, len(pkgDirs))
	for _, d := range pkgDirs {
		inPkg[d] = struct{}{}
	}
	var deps []string
	for _, d := range pkgDirs {
		for _, m := range []map[string][]string{h.deps.ProdDeps, h.deps.TestDeps} {
			for _, dep := range m[d] {
				if _, ok := inPkg[dep]; !ok {
					deps = append(deps, dep)
				}
			}
		}
	}
	return deps
}

// hashPkgFiles fingerprints non-test .go files and //go:embed inputs of dir
// and its transitive local production dependencies, memoized per dir.
func (h *Hasher) hashPkgFiles(dir string) (string, error) {
	if v, ok := h.pkgHashes[dir]; ok {
		return v, nil
	}
	pkgDirs := append([]string{dir}, h.deps.ProdDeps[dir]...)
	files, err := goFilesIn(pkgDirs, goFilesNonTest)
	if err != nil {
		return "", err
	}
	hh := sha256.New()
	if err := h.writeFileHashes(hh, "", files); err != nil {
		return "", err
	}
	if err := h.writeEmbedHashes(hh, "", pkgDirs); err != nil {
		return "", err
	}
	v := hex.EncodeToString(hh.Sum(nil))
	h.pkgHashes[dir] = v
	return v, nil
}

// hashPkgTests fingerprints every file outside pkgDir's own pkg_hash that can
// affect tests covering pkgDir, memoized per pkgDir:
//   - all *_test.go files in pkgDir
//   - all .go files (test and non-test) and embeds of each foreign suite dir
//   - non-test .go files and embeds of transitive local test dependencies of
//     pkgDir and its foreign suites (excluding pkgDir itself)
func (h *Hasher) hashPkgTests(pkgDir string) (string, error) {
	if v, ok := h.testHashes[pkgDir]; ok {
		return v, nil
	}
	files, err := goFilesIn([]string{pkgDir}, goFilesTestsOnly)
	if err != nil {
		return "", err
	}

	var foreignDirs []string
	for _, d := range h.deps.ForeignSuites[pkgDir] {
		if d != pkgDir {
			foreignDirs = append(foreignDirs, d)
		}
	}
	foreignFiles, err := goFilesIn(foreignDirs, goFilesAll)
	if err != nil {
		return "", err
	}
	files = append(files, foreignFiles...)

	var depDirs []string
	for _, owner := range append([]string{pkgDir}, foreignDirs...) {
		for _, dep := range h.deps.TestDeps[owner] {
			if dep != pkgDir {
				depDirs = append(depDirs, dep)
			}
		}
	}
	depFiles, err := goFilesIn(depDirs, goFilesNonTest)
	if err != nil {
		return "", err
	}
	files = append(files, depFiles...)

	hh := sha256.New()
	if err := h.writeFileHashes(hh, "", files); err != nil {
		return "", err
	}
	if err := h.writeEmbedHashes(hh, "embed:", slices.Concat(foreignDirs, depDirs)); err != nil {
		return "", err
	}
	v := hex.EncodeToString(hh.Sum(nil))
	h.testHashes[pkgDir] = v
	return v, nil
}

// HashCoverageInputs fingerprints every input that can change the coverage
// profile produced by `go test -coverprofile`.
func (h *Hasher) HashCoverageInputs(in CoverageKeyInput) (string, error) {
	files, err := goFilesIn(in.PkgDirs, goFilesAll)
	if err != nil {
		return "", err
	}
	depDirs := h.depDirsFor(in.PkgDirs)
	depFiles, err := goFilesIn(depDirs, goFilesNonTest)
	if err != nil {
		return "", err
	}

	hh := sha256.New()
	if err := h.writeFileHashes(hh, "", files); err != nil {
		return "", err
	}
	if err := h.writeFileHashes(hh, "dep:", depFiles); err != nil {
		return "", err
	}
	if err := h.writeEmbedHashes(hh, "embed:", slices.Concat(in.PkgDirs, depDirs)); err != nil {
		return "", fmt.Errorf("hashing embedded files: %w", err)
	}

	modHex, err := h.file(filepath.Join(in.ProjectDir, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("hashing go.mod: %w", err)
	}
	fmt.Fprintf(hh, "gomod:%d:%s|", len(modHex), modHex)

	sumHex := ""
	if v, err := h.file(filepath.Join(in.ProjectDir, "go.sum")); err == nil {
		sumHex = v
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("hashing go.sum: %w", err)
	}
	fmt.Fprintf(hh, "gosum:%d:%s|", len(sumHex), sumHex)

	fmt.Fprintf(hh, "coverpkg:%d:%s|", len(in.CoverPkg), in.CoverPkg)
	fmt.Fprintf(hh, "tags:%d:%s|", len(in.Tags), in.Tags)
	fmt.Fprintf(hh, "testflags:%d:%s|", len(in.TestFlags), in.TestFlags)
	fmt.Fprintf(hh, "toolchain:%d:%s|", len(in.Toolchain), in.Toolchain)
	fmt.Fprintf(hh, "env:%d:%s|", len(in.EnvSnapshot), in.EnvSnapshot)

	return hex.EncodeToString(hh.Sum(nil)), nil
}

// Load reads the cache from path, returning an empty Cache stamped with the
// caller's identity if missing, unreadable, invalid JSON, or mismatched on any
// metadata gate field. Never returns nil.
func Load(path, goModule, toolVersion, buildTags, testFlags, goToolchain string) *Cache {
	empty := &Cache{
		SchemaVersion: SchemaVersion,
		GoModule:      goModule,
		ToolVersion:   toolVersion,
		BuildTags:     buildTags,
		TestFlags:     testFlags,
		GoToolchain:   goToolchain,
	}
	var c Cache
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	if c.SchemaVersion != SchemaVersion || c.GoModule != goModule || c.ToolVersion != toolVersion ||
		c.BuildTags != buildTags || c.TestFlags != testFlags || c.GoToolchain != goToolchain {
		return empty
	}
	return &c
}

// Save writes c to path atomically via a temp file in the same directory.
func Save(c *Cache, path string) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="directory mode bits are masked by umask and observably irrelevant to cache persistence"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".gomutants-cache-*.tmp")
	if err != nil {
		return err
	}
	data, _ := json.Marshal(c)
	return commitTempFile(tmp, data, path)
}

func commitTempFile(tmp *os.File, data []byte, dst string) error {
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

var reusableStatus = map[string]mutator.MutantStatus{
	mutator.StatusKilled.String():     mutator.StatusKilled,
	mutator.StatusLived.String():      mutator.StatusLived,
	mutator.StatusTimedOut.String():   mutator.StatusTimedOut,
	mutator.StatusNotViable.String():  mutator.StatusNotViable,
	mutator.StatusEquivalent.String(): mutator.StatusEquivalent,
}

// needsTestsHash reports whether a reusable status depends on test content.
// Only NOT_VIABLE (compile failure) is test-independent; EQUIVALENT still
// checks tests_hash because a run with TCE off downgrades it to LIVED.
func needsTestsHash(s mutator.MutantStatus) bool {
	return s != mutator.StatusNotViable
}

// Lookup applies cache hits to pending mutants in place and returns the count.
// Hash failures are treated as misses.
func (c *Cache) Lookup(mutants []mutator.Mutant, h *Hasher) int {
	if c == nil {
		return 0
	}
	idx := make(map[entryKey]Entry, len(c.Entries))
	for _, e := range c.Entries {
		idx[e.entryKey] = e
	}
	hits := 0
	for i := range mutants {
		if lookupMutant(&mutants[i], idx, h) {
			hits++
		}
	}
	return hits
}

func lookupMutant(m *mutator.Mutant, idx map[entryKey]Entry, h *Hasher) bool {
	if m.Status != mutator.StatusPending {
		return false
	}
	entry := idx[mutantKey(*m)]
	status, ok := reusableStatus[entry.Status]
	if !ok {
		return false
	}
	dir := filepath.Dir(m.File)
	pkgHash, err := h.hashPkgFiles(dir)
	if err != nil || pkgHash != entry.PkgHash {
		return false
	}
	if needsTestsHash(status) {
		testsHash, err := h.hashPkgTests(dir)
		if err != nil || testsHash != entry.TestsHash {
			return false
		}
	}
	m.Status = status
	m.Duration = time.Duration(entry.DurationMs) * time.Millisecond
	m.Rechecked = entry.Rechecked
	m.FromCache = true
	return true
}

// Update merges this run's terminal outcomes into c and garbage-collects prior
// entries whose package no longer matches. Entries whose package directory is
// unreadable (non-ErrNotExist) are preserved so a transient I/O error during a
// checkpoint never wipes a warm cache; Lookup still re-verifies every entry.
func (c *Cache) Update(mutants []mutator.Mutant, h *Hasher, projectDir string) {
	if c == nil {
		return
	}
	newByKey := make(map[entryKey]Entry, len(mutants))
	for _, m := range mutants {
		if _, ok := reusableStatus[m.Status.String()]; !ok {
			continue
		}
		dir := filepath.Dir(m.File)
		pkgHash, err := h.hashPkgFiles(dir)
		if err != nil {
			continue
		}
		var testsHash string
		if needsTestsHash(m.Status) {
			testsHash, err = h.hashPkgTests(dir)
			if err != nil {
				continue
			}
		}
		key := mutantKey(m)
		newByKey[key] = Entry{
			entryKey:   key,
			PkgHash:    pkgHash,
			TestsHash:  testsHash,
			Status:     m.Status.String(),
			DurationMs: m.Duration.Milliseconds(),
			Rechecked:  m.Rechecked,
		}
	}

	for _, prior := range c.Entries {
		if _, overwritten := newByKey[prior.entryKey]; overwritten {
			continue
		}
		dir := filepath.Dir(filepath.Join(projectDir, prior.RelFile))
		curPkgHash, err := h.hashPkgFiles(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				newByKey[prior.entryKey] = prior
			}
			continue
		}
		if curPkgHash == prior.PkgHash {
			newByKey[prior.entryKey] = prior
		}
	}

	merged := make([]Entry, 0, len(newByKey))
	for _, e := range newByKey {
		merged = append(merged, e)
	}
	slices.SortFunc(merged, func(a, b Entry) int {
		return cmp.Or(
			cmp.Compare(a.RelFile, b.RelFile),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Col, b.Col),
			cmp.Compare(a.StartOffset, b.StartOffset),
			cmp.Compare(a.Type, b.Type),
			cmp.Compare(a.Original, b.Original),
			cmp.Compare(a.Replacement, b.Replacement),
		)
	})
	c.Entries = merged
}
