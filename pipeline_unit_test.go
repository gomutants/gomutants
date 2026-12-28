package main

import (
	"bytes"
	"context"
	"errors"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/discover"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/report"
)

func savePipelineSetupSeams(t *testing.T) {
	t.Helper()
	origOut, origErr := stdout, stderr
	origGetwd, origGoRoot, origGoVer, origLoad := getwdFunc, goRootFunc, goVersionFunc, cacheLoadFunc
	origResolve, origClosure, origDeps := resolvePackagesFunc, integrationClosureFunc, resolveDepsFunc
	t.Cleanup(func() {
		stdout, stderr = origOut, origErr
		getwdFunc, goRootFunc, goVersionFunc, cacheLoadFunc = origGetwd, origGoRoot, origGoVer, origLoad
		resolvePackagesFunc, integrationClosureFunc, resolveDepsFunc = origResolve, origClosure, origDeps
	})
}

func TestPipelineSetupErrorsAndMutatorWarnings(t *testing.T) {
	savePipelineSetupSeams(t)

	dir := t.TempDir()
	boom := errors.New("boom")

	// Missing go.mod -> readModuleName error.
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf
	getwdFunc = func() (string, error) { return dir, nil }
	mr := &mutationRun{cfg: config.Default()}
	if err := mr.setup(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing go.mod setup err = %v", err)
	}

	// Write go.mod; goRootFunc failure wraps boom.
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goRootFunc = func(context.Context, string) (string, error) { return "", boom }
	if err := mr.setup(context.Background()); !errors.Is(err, boom) {
		t.Errorf("goRoot err = %v, want %v", err, boom)
	}

	// Unknown mutator warnings (1 in --only, 1 in --disable, and 0 unknown -> no hint).
	goRootFunc = func(context.Context, string) (string, error) { return "/goroot", nil }
	goVersionFunc = func(context.Context) string { return "go1.26.0" }
	var loadedToolchain string
	cacheLoadFunc = func(_, _, _, _, _, tc string) *cache.Cache {
		loadedToolchain = tc
		return &cache.Cache{}
	}

	type setupWarnCase struct {
		only, disable []string
		wantHint      bool
		wantSubstr    []string
	}
	cases := []setupWarnCase{
		{[]string{"NO_SUCH_ONLY"}, nil, true, []string{"NO_SUCH_ONLY"}},
		{nil, []string{"NO_SUCH_DISABLE"}, true, []string{"NO_SUCH_DISABLE"}},
		{[]string{"NO_SUCH_ONLY"}, []string{"NO_SUCH_DISABLE"}, true, []string{"NO_SUCH_ONLY", "NO_SUCH_DISABLE"}},
		{nil, nil, false, nil},
	}
	for _, tc := range cases {
		out.Reset()
		errBuf.Reset()
		mr = &mutationRun{
			cfg:  config.Config{Cache: "c.json", Workers: 2, Verbose: true, Only: tc.only, Disable: tc.disable},
			opts: runOptions{packages: []string{"./..."}},
		}
		if err := mr.setup(context.Background()); err != nil {
			t.Fatalf("setup(%v,%v): %v", tc.only, tc.disable, err)
		}
		if loadedToolchain != "go1.26.0" {
			t.Errorf("goToolchain = %q, want go1.26.0", loadedToolchain)
		}
		assertSetupOutput(t, mr, &out, errBuf.String(), tc.wantHint, tc.wantSubstr)
	}
}

func assertSetupOutput(t *testing.T, mr *mutationRun, out *bytes.Buffer, errStr string, wantHint bool, wantSubstr []string) {
	t.Helper()
	if got := strings.Contains(errStr, "--list-mutators"); got != wantHint {
		t.Errorf("hint = %v, want %v; stderr=%q", got, wantHint, errStr)
	}
	for _, sub := range wantSubstr {
		if !strings.Contains(errStr, sub) {
			t.Errorf("missing unknown mutator warning %q in stderr: %q", sub, errStr)
		}
	}
	if mr.coverStart.IsZero() {
		t.Error("setup did not initialize coverStart")
	}
	if !strings.Contains(out.String(), "Workers: 2") {
		t.Errorf("missing header in stdout: %q", out.String())
	}
	// Check mr.term was initialized with total == 0 (kills 0 -> -1 and 0 -> 1).
	out.Reset()
	mr.term.OnResult(mutator.Mutant{Status: mutator.StatusKilled, RelFile: "a.go", Line: 1, Col: 1})
	if !strings.Contains(out.String(), "[1/0]") {
		t.Errorf("expected initial terminal total=0 ([1/0]), got %q", out.String())
	}
}

func TestPipelineResolvePackagesAndCoverageScope(t *testing.T) {
	savePipelineSetupSeams(t)

	dir := t.TempDir()
	var out bytes.Buffer

	// resolvePackages: with 0 excluded files and with 1 excluded file.
	ex, _ := discover.NewExcluder([]string{`skip\.go$`})
	for _, tc := range []struct {
		files       []string
		wantExclude bool
	}{
		{[]string{"keep.go"}, false},
		{[]string{"keep.go", "skip.go"}, true},
	} {
		out.Reset()
		resolvePackagesFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
			return []discover.Package{{ImportPath: "example.com/m", Dir: dir, GoFiles: tc.files}}, nil
		}
		mr := &mutationRun{
			projectDir: dir,
			term:       report.NewTerminal(&out, 0, false, false),
			filters:    runFilters{excluder: ex},
		}
		if err := mr.resolvePackages(context.Background()); err != nil {
			t.Fatalf("resolvePackages: %v", err)
		}
		if !slices.Equal(mr.allPkgDirs, []string{dir}) {
			t.Errorf("allPkgDirs = %v", mr.allPkgDirs)
		}
		if !strings.Contains(out.String(), "Resolving packages...") {
			t.Errorf("missing Phase line: %q", out.String())
		}
		if got := strings.Contains(out.String(), "1 files excluded"); got != tc.wantExclude {
			t.Errorf("excluded count = %v, want %v; out=%q", got, tc.wantExclude, out.String())
		}
	}

	// resolveCoverageScope: non-integration vs integration.
	mr := &mutationRun{
		opts:       runOptions{packages: []string{"./pkg"}},
		cfg:        config.Config{CoverPkg: "./..."},
		allPkgDirs: []string{"/a"},
	}
	mr.resolveCoverageScope(context.Background())
	if !slices.Equal(mr.coveragePatterns, []string{"./pkg"}) || !slices.Equal(mr.rDirs, []string{"/a"}) || mr.coverPkgEff != "./..." {
		t.Errorf("non-integration scope = (%v, %v, %q)", mr.coveragePatterns, mr.rDirs, mr.coverPkgEff)
	}
	integrationClosureFunc = func(ctx context.Context, _ string, _ []string, _, _ string) ([]string, []string, string, error) {
		if ctx == nil {
			t.Error("integrationClosureFunc received nil context")
		}
		return []string{"m/app"}, []string{"/app"}, "m/lib", nil
	}
	mr.cfg.Integration = true
	mr.resolveCoverageScope(context.Background())
	if !slices.Equal(mr.coveragePatterns, []string{"m/app"}) || !slices.Equal(mr.rDirs, []string{"/app"}) || mr.coverPkgEff != "m/lib" {
		t.Errorf("integration scope = (%v, %v, %q)", mr.coveragePatterns, mr.rDirs, mr.coverPkgEff)
	}
}

func TestPipelineResolveCacheDepsErrorsAndPatterns(t *testing.T) {
	savePipelineSetupSeams(t)

	var errBuf bytes.Buffer
	stderr = &errBuf
	boom := errors.New("boom")

	// nil cache is a no-op even when coveragePatterns is non-empty.
	depsCalls := 0
	resolveDepsFunc = func(_ context.Context, _, _ string, _ []string, _ string) (*discover.PackageDeps, error) {
		depsCalls++
		return nil, boom
	}
	mr := &mutationRun{loadedCache: nil, coveragePatterns: []string{"./a"}}
	mr.resolveCacheDeps(context.Background())
	if depsCalls != 0 {
		t.Error("resolveCacheDeps should skip when loadedCache is nil")
	}

	// Error disables cache and warns; non-integration with coverPkgEff appends patterns.
	var gotPats []string
	resolveDepsFunc = func(_ context.Context, _, _ string, pats []string, _ string) (*discover.PackageDeps, error) {
		gotPats = pats
		return nil, boom
	}
	mr = &mutationRun{
		loadedCache:      &cache.Cache{},
		coveragePatterns: []string{"./a"},
		coverPkgEff:      "./b,./c",
	}
	mr.resolveCacheDeps(context.Background())
	if mr.loadedCache != nil || !strings.Contains(errBuf.String(), "disabling cache") {
		t.Errorf("error should nil loadedCache and warn; cache=%v stderr=%q", mr.loadedCache, errBuf.String())
	}
	if !slices.Equal(gotPats, []string{"./a", "./b", "./c"}) {
		t.Errorf("non-integration coverPkgEff patterns = %v", gotPats)
	}

	// Non-integration with empty coverPkgEff must NOT append "" to patterns.
	mr = &mutationRun{
		loadedCache:      &cache.Cache{},
		coveragePatterns: []string{"./a"},
		coverPkgEff:      "",
	}
	mr.resolveCacheDeps(context.Background())
	if !slices.Equal(gotPats, []string{"./a"}) {
		t.Errorf("empty coverPkgEff patterns = %v, want [./a]", gotPats)
	}
}

func TestPipelineResolveCacheDepsEmbedsAndForeignSuites(t *testing.T) {
	savePipelineSetupSeams(t)

	depDir := t.TempDir()
	embedFile := filepath.Join(depDir, "data.txt")
	if err := os.WriteFile(embedFile, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "x.go"), []byte("package d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	suiteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(suiteDir, "s_test.go"), []byte("package s\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var gotPats []string
	resolveDepsFunc = func(_ context.Context, _, _ string, pats []string, _ string) (*discover.PackageDeps, error) {
		gotPats = pats
		return &discover.PackageDeps{
			ProdDeps:   map[string][]string{depDir: {depDir}},
			TestDeps:   map[string][]string{suiteDir: {depDir}},
			EmbedFiles: map[string][]string{depDir: {"data.txt"}},
		}, nil
	}

	// Integration mode must NOT re-append coverPkgEff to patterns, and foreignSuites is built.
	mr := &mutationRun{
		loadedCache:      &cache.Cache{},
		cfg:              config.Config{Integration: true},
		coveragePatterns: []string{"./app"},
		coverPkgEff:      "./lib",
		rDirs:            []string{suiteDir},
	}
	mr.resolveCacheDeps(context.Background())
	if !slices.Equal(gotPats, []string{"./app"}) {
		t.Errorf("integration patterns should not append coverPkgEff: %v", gotPats)
	}
	h1, t1 := cachePkgAndTestHashes(t, mr.hasher, depDir)
	// Editing embedFile must change PkgHash (proves maps.Copy(embeds, deps.EmbedFiles) ran).
	if err := os.WriteFile(embedFile, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Editing foreign suite test must change TestsHash (proves foreignSuites wired).
	if err := os.WriteFile(filepath.Join(suiteDir, "s_test.go"), []byte("package s // edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mr.resolveCacheDeps(context.Background())
	h2, t2 := cachePkgAndTestHashes(t, mr.hasher, depDir)
	if h1 == h2 {
		t.Error("deps.EmbedFiles did not affect pkg hash")
	}
	if t1 == t2 {
		t.Error("foreignSuites did not affect tests hash under --integration")
	}

	// Non-integration with CoverPkg != "" also populates foreignSuites.
	mr = &mutationRun{
		loadedCache:      &cache.Cache{},
		cfg:              config.Config{CoverPkg: "./..."},
		coveragePatterns: []string{"./app"},
		rDirs:            []string{suiteDir},
	}
	mr.resolveCacheDeps(context.Background())
	_, t3 := cachePkgAndTestHashes(t, mr.hasher, depDir)
	if err := os.WriteFile(filepath.Join(suiteDir, "s_test.go"), []byte("package s // edit2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mr.resolveCacheDeps(context.Background())
	_, t4 := cachePkgAndTestHashes(t, mr.hasher, depDir)
	if t3 == t4 {
		t.Error("foreignSuites did not affect tests hash under --coverpkg")
	}
}

func cachePkgAndTestHashes(t *testing.T, h *cache.Hasher, pDir string) (string, string) {
	t.Helper()
	c := &cache.Cache{}
	c.Update([]mutator.Mutant{{File: filepath.Join(pDir, "x.go"), RelFile: "x.go", Status: mutator.StatusKilled}}, h, pDir)
	if len(c.Entries) != 1 {
		t.Fatalf("expected 1 cache entry, got %d", len(c.Entries))
	}
	return c.Entries[0].PkgHash, c.Entries[0].TestsHash
}

func setupDirectiveFixture(t *testing.T) (dir, srcPath string, pkg, emptyPkg discover.Package, enabled []mutator.Mutator) {
	t.Helper()
	dir = t.TempDir()
	srcPath = filepath.Join(dir, "a.go")
	src := "package m\n\n// gomutants:disable-next-line BOGUS_NAME\nfunc Add(a, b int) int {\n\t// gomutants:disable-next-line ARITHMETIC_BASE reason=\"ok\"\n\treturn a + b\n}\n"
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg = discover.Package{ImportPath: "example.com/m", Dir: dir, GoFiles: []string{"a.go"}}
	emptyPkg = discover.Package{ImportPath: "example.com/empty", Dir: dir}
	enabled = mutator.NewRegistry().EnabledMutators(nil, nil)
	return dir, srcPath, pkg, emptyPkg, enabled
}

func TestPipelineCheckRunMutantID(t *testing.T) {
	origErr := stderr
	origGitRoot := gitRootFunc
	t.Cleanup(func() {
		stderr = origErr
		gitRootFunc = origGitRoot
	})

	dir, _, pkg, emptyPkg, enabled := setupDirectiveFixture(t)
	var errBuf bytes.Buffer
	stderr = &errBuf

	// discoveryPkgs returns mr.pkgs directly without copying when RunMutantID == "".
	mr := &mutationRun{projectDir: dir, pkgs: []discover.Package{pkg}}
	if got := mr.discoveryPkgs(); len(got) != 1 || &got[0] != &mr.pkgs[0] {
		t.Errorf("discoveryPkgs empty ID did not return mr.pkgs directly: %+v", got)
	}

	// checkRunMutantID: no matching files in scope (emptyPkg only).
	mr = &mutationRun{
		projectDir:      dir,
		pkgs:            []discover.Package{emptyPkg},
		enabledMutators: enabled,
		cfg:             config.Config{RunMutantID: "a.go:Add:RETURN_ZERO#1"},
	}
	if err := mr.checkRunMutantID(context.Background()); err == nil || !strings.Contains(err.Error(), "no source file") {
		t.Errorf("empty scope err = %v", err)
	}

	// checkRunMutantID: unknown mutant ID fails with FilterByStableID usage error.
	errBuf.Reset()
	mr.pkgs = []discover.Package{emptyPkg, pkg}
	mr.cfg.RunMutantID = "a.go:Add:NO_SUCH#1"
	if err := mr.checkRunMutantID(context.Background()); err == nil || exitCodeForError(err) != exitCodeUsageError || !strings.Contains(err.Error(), "no mutant matches") {
		t.Errorf("unknown ID err = %v", err)
	}

	// checkRunMutantID: suppressed mutant returns usageError and flushes buffered directive warnings.
	errBuf.Reset()
	mr.cfg.RunMutantID = "a.go:Add:ARITHMETIC_BASE#1"
	if err := mr.checkRunMutantID(context.Background()); err == nil || !strings.Contains(err.Error(), "suppressed") {
		t.Errorf("suppressed ID err = %v", err)
	}
	if !strings.Contains(errBuf.String(), "BOGUS_NAME") {
		t.Errorf("expected buffered directive warning on error, got %q", errBuf.String())
	}

	// checkRunMutantID: filterBySource error (--changed-since git failure) propagates.
	boom := errors.New("git boom")
	gitRootFunc = func(context.Context, string) (string, error) { return "", boom }
	mr.cfg.RunMutantID = "a.go:Add:RETURN_ZERO#1"
	mr.cfg.ChangedSince = "main"
	if err := mr.checkRunMutantID(context.Background()); !errors.Is(err, boom) {
		t.Errorf("gitRoot err = %v, want %v", err, boom)
	}

	// checkRunMutantID: valid mutant succeeds without printing warnings and sets earlyTarget.
	errBuf.Reset()
	mr.cfg.ChangedSince = ""
	if err := mr.checkRunMutantID(context.Background()); err != nil {
		t.Fatalf("valid checkRunMutantID: %v", err)
	}
	if errBuf.Len() != 0 {
		t.Errorf("valid checkRunMutantID should hold back warnings, got %q", errBuf.String())
	}
	if mr.earlyTarget.StableID != "a.go:Add:RETURN_ZERO#1" {
		t.Errorf("earlyTarget = %+v", mr.earlyTarget)
	}
}

func TestPipelineDiscoverMutantsWithRunMutantID(t *testing.T) {
	origErr := stderr
	t.Cleanup(func() { stderr = origErr })

	dir, _, pkg, emptyPkg, enabled := setupDirectiveFixture(t)
	var outBuf, errBuf bytes.Buffer
	stderr = &errBuf

	mr := &mutationRun{
		projectDir:      dir,
		pkgs:            []discover.Package{emptyPkg, pkg},
		enabledMutators: enabled,
		cfg:             config.Config{RunMutantID: "a.go:Add:RETURN_ZERO#1", Verbose: true},
		term:            report.NewTerminal(&outBuf, 0, false, false),
	}
	if err := mr.checkRunMutantID(context.Background()); err != nil {
		t.Fatalf("checkRunMutantID: %v", err)
	}

	// discoverMutants with RunMutantID: happy path sets runTarget.
	mr.profile, _ = coverage.ParseBytes([]byte("mode: set\nexample.com/m/a.go:6.2,6.14 1 1\n"))
	parsed, err := mr.discoverMutants(context.Background())
	if err != nil {
		t.Fatalf("discoverMutants valid RunMutantID: %v", err)
	}
	if parsed == nil || mr.runTarget == nil || mr.runTarget.StableID != "a.go:Add:RETURN_ZERO#1" {
		t.Errorf("parsed=%v runTarget=%+v", parsed != nil, mr.runTarget)
	}
	if mr.pendingCount != 1 || !strings.Contains(outBuf.String(), "1 found (0 not covered, 1 to test)") {
		t.Errorf("pendingCount=%d out=%q", mr.pendingCount, outBuf.String())
	}

	// discoverMutants with RunMutantID: FilterByStableID fails.
	mr.cfg.RunMutantID = "a.go:Add:NO_SUCH#1"
	if _, err := mr.discoverMutants(context.Background()); err == nil {
		t.Error("expected FilterByStableID error in discoverMutants")
	}

	// discoverMutants with RunMutantID: checkSameRunTarget mismatch.
	mr.cfg.RunMutantID = "a.go:Add:RETURN_ZERO#1"
	mr.earlyTarget.Line = 999
	if _, err := mr.discoverMutants(context.Background()); err == nil || !strings.Contains(err.Error(), "changed during the run") {
		t.Errorf("checkSameRunTarget mismatch err = %v", err)
	}

	// discoverMutants with RunMutantID dropped by suppression after baseline.
	mr.cfg.RunMutantID = "a.go:Add:ARITHMETIC_BASE#1"
	mr.earlyTarget = mutator.Mutant{StableID: "a.go:Add:ARITHMETIC_BASE#1", Line: 6, Col: 11, Original: "+"}
	errBuf.Reset()
	if _, err := mr.discoverMutants(context.Background()); err == nil || !strings.Contains(err.Error(), "suppressed") {
		t.Errorf("dropped RunMutantID err = %v", err)
	}
	if !strings.Contains(errBuf.String(), "suppressed ARITHMETIC_BASE") {
		t.Errorf("verbose should log suppressed mutant to stderr, got %q", errBuf.String())
	}
}

func TestPipelineDiscoverMutantsAllAndChangedLines(t *testing.T) {
	origErr := stderr
	origGitRoot, origGitDiff := gitRootFunc, runGitDiffFunc
	t.Cleanup(func() {
		stderr = origErr
		gitRootFunc, runGitDiffFunc = origGitRoot, origGitDiff
	})

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "a.go")
	src2 := "package m\n\nimport \"fmt\"\n\nfunc F(a int) int {\n\tfmt.Println(a + 1)\n\treturn a + 2\n}\n"
	if err := os.WriteFile(srcPath, []byte(src2), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := discover.Package{ImportPath: "example.com/m", Dir: dir, GoFiles: []string{"a.go"}}
	callEx, _ := discover.NewCallExcluder([]string{"fmt.Println"})

	var outBuf, errBuf bytes.Buffer
	stderr = &errBuf
	mr := &mutationRun{
		projectDir:      dir,
		pkgs:            []discover.Package{pkg},
		enabledMutators: mutator.NewRegistry().EnabledMutators(nil, nil),
		filters:         runFilters{callExcluder: callEx},
		term:            report.NewTerminal(&outBuf, 0, false, false),
		pendingCount:    99, // must be reset to 0 before counting
	}
	mr.profile, _ = coverage.ParseBytes([]byte("mode: set\n"))
	if _, err := mr.discoverMutants(context.Background()); err != nil {
		t.Fatalf("discoverMutants all: %v", err)
	}
	if mr.pendingCount != 0 || len(mr.callSuppressed) == 0 || len(mr.suppressed) == 0 {
		t.Errorf("pending=%d callSup=%d sup=%d", mr.pendingCount, len(mr.callSuppressed), len(mr.suppressed))
	}
	wantFound := "found (" + string(rune('0'+len(mr.mutants))) + " not covered, 0 to test)"
	if len(mr.mutants) == 0 || !strings.Contains(outBuf.String(), wantFound) || !strings.Contains(outBuf.String(), "Discovering mutants...") {
		t.Errorf("out = %q, want %q (len=%d)", outBuf.String(), wantFound, len(mr.mutants))
	}

	// changedLines: RunGitDiff error, then success + memoised second call, plus FilterByDiff.
	boom := errors.New("git boom")
	gitRootFunc = func(context.Context, string) (string, error) { return dir, nil }
	runGitDiffFunc = func(context.Context, string, string) (map[string][]discover.LineRange, error) {
		return nil, boom
	}
	mr.cfg.ChangedSince = "main"
	if _, _, err := mr.changedLines(context.Background()); !errors.Is(err, boom) {
		t.Errorf("RunGitDiff err = %v, want %v", err, boom)
	}
	diffCalls := 0
	runGitDiffFunc = func(context.Context, string, string) (map[string][]discover.LineRange, error) {
		diffCalls++
		return map[string][]discover.LineRange{"a.go": {{Start: 7, End: 7}}}, nil
	}
	root, ranges, err := mr.changedLines(context.Background())
	if err != nil || root != dir || len(ranges["a.go"]) != 1 {
		t.Fatalf("changedLines = (%q, %v, %v)", root, ranges, err)
	}
	// Second call hits diffLoaded memoisation.
	if _, _, err := mr.changedLines(context.Background()); err != nil || diffCalls != 1 {
		t.Errorf("changedLines memoisation: err=%v calls=%d", err, diffCalls)
	}
	// filterBySource applies FilterByDiff.
	kept, _, _, err := mr.filterBySource(context.Background(), token.NewFileSet(), []mutator.Mutant{
		{File: srcPath, Line: 6},
		{File: srcPath, Line: 7},
	}, nil, &errBuf)
	if err != nil || len(kept) != 1 || kept[0].Line != 7 {
		t.Errorf("filterBySource with diff: kept=%+v err=%v", kept, err)
	}
}

func savePipelineCoverageSeams(t *testing.T) {
	t.Helper()
	origErr := stderr
	origCov, origParse, origBase, origMap := runCoverageFunc, parseBytesFunc, measureBaselineFunc, buildTestMapFunc
	origResolveCov := resolveCoverPkgFunc
	t.Cleanup(func() {
		stderr = origErr
		runCoverageFunc, parseBytesFunc, measureBaselineFunc, buildTestMapFunc = origCov, origParse, origBase, origMap
		resolveCoverPkgFunc = origResolveCov
	})
}

func TestPipelineCollectCoverageFreshAndErrors(t *testing.T) {
	savePipelineCoverageSeams(t)

	dir := t.TempDir()
	var out bytes.Buffer
	boom := errors.New("boom")

	// collectCoverage: unreadable profilePath wraps os.ErrNotExist.
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return filepath.Join(dir, "missing.cov"), nil
	}
	mr := &mutationRun{term: report.NewTerminal(&out, 0, false, false)}
	if err := mr.collectCoverage(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing profile err = %v, want os.ErrNotExist", err)
	}

	// collectCoverage: parseBytesFunc error propagates.
	covPath := filepath.Join(dir, "cov.out")
	if err := os.WriteFile(covPath, []byte("mode: set\nexample.com/m/a.go:2.14,2.30 1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return covPath, nil
	}
	parseBytesFunc = func([]byte) (*coverage.Profile, error) { return nil, boom }
	if err := mr.collectCoverage(context.Background()); !errors.Is(err, boom) {
		t.Errorf("parse err = %v, want %v", err, boom)
	}

	// collectCoverage: fresh run populates profileBytes and coverStart, prints Phase + PhaseDone.
	parseBytesFunc = coverage.ParseBytes
	out.Reset()
	mr = &mutationRun{term: report.NewTerminal(&out, 0, false, false)}
	if err := mr.collectCoverage(context.Background()); err != nil {
		t.Fatalf("collectCoverage fresh: %v", err)
	}
	if len(mr.profileBytes) == 0 || mr.coverStart.IsZero() {
		t.Errorf("profileBytes=%d coverStart=%v", len(mr.profileBytes), mr.coverStart)
	}
	if !strings.Contains(out.String(), "Collecting coverage...") || !strings.Contains(out.String(), "done (") || strings.Contains(out.String(), ", cached") {
		t.Errorf("fresh collectCoverage output = %q", out.String())
	}
}

func TestPipelineCachedCoverageProfile(t *testing.T) {
	savePipelineCoverageSeams(t)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package m\nfunc F() int { return 1 + 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "b.go"), []byte("package b\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	boom := errors.New("boom")
	h := cache.NewHasher(nil, cache.Deps{})
	mrInt := &mutationRun{
		projectDir:  dir,
		rDirs:       []string{dir, dir2},
		pkgs:        []discover.Package{{Dir: dir}},
		cfg:         config.Config{Integration: true},
		hasher:      h,
		loadedCache: &cache.Cache{},
		term:        report.NewTerminal(&out, 0, false, false),
	}
	// First call misses (empty cache) and hashes mr.rDirs (different from hashing only mr.pkgs).
	if hit := mrInt.cachedCoverageProfile(context.Background()); hit || mrInt.coverageKey == "" {
		t.Fatalf("first cachedCoverageProfile: hit=%v key=%q", hit, mrInt.coverageKey)
	}
	key := mrInt.coverageKey
	mrOnlyDir := &mutationRun{
		projectDir:  dir,
		rDirs:       []string{dir},
		pkgs:        []discover.Package{{Dir: dir}},
		cfg:         config.Config{Integration: true},
		hasher:      cache.NewHasher(nil, cache.Deps{}),
		loadedCache: &cache.Cache{},
	}
	mrOnlyDir.cachedCoverageProfile(context.Background())
	if mrOnlyDir.coverageKey == key {
		t.Error("integration cachedCoverageProfile did not hash mr.rDirs")
	}

	assertCachedCoverageMisses(t, mrInt, key, boom)

	// Key matches + valid profile -> hit! Also test via collectCoverage to check ", cached" suffix.
	parseBytesFunc = coverage.ParseBytes
	out.Reset()
	mrInt.profile = nil
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return "", errors.New("should not run coverage on cache hit")
	}
	if err := mrInt.collectCoverage(context.Background()); err != nil {
		t.Fatalf("collectCoverage cached: %v", err)
	}
	if !mrInt.coverFromCache || mrInt.profile == nil || !strings.Contains(out.String(), ", cached") {
		t.Errorf("cached collectCoverage: fromCache=%v profile=%v out=%q", mrInt.coverFromCache, mrInt.profile != nil, out.String())
	}

	// Non-integration with coverPkg resolution error -> derr != nil -> miss, key stays "".
	resolveCoverPkgFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return nil, boom
	}
	mrNonInt := &mutationRun{
		projectDir:  dir,
		pkgs:        []discover.Package{{Dir: dir}},
		coverPkgEff: "./...",
		hasher:      h,
		loadedCache: &cache.Cache{CoverageKey: "", CoverageProfile: "mode: set\n"},
	}
	if mrNonInt.cachedCoverageProfile(context.Background()) || mrNonInt.coverageKey != "" {
		t.Errorf("derr should skip hashing and miss: key=%q", mrNonInt.coverageKey)
	}
	// Non-integration with non-existent pkg dir -> HashCoverageInputs returns error -> key stays "".
	mrBadDir := &mutationRun{
		projectDir:  dir,
		pkgs:        []discover.Package{{Dir: filepath.Join(dir, "nope")}},
		hasher:      h,
		loadedCache: &cache.Cache{CoverageKey: "", CoverageProfile: "mode: set\n"},
	}
	if mrBadDir.cachedCoverageProfile(context.Background()) || mrBadDir.coverageKey != "" {
		t.Errorf("herr should miss: key=%q", mrBadDir.coverageKey)
	}
}

func assertCachedCoverageMisses(t *testing.T, mrInt *mutationRun, key string, boom error) {
	t.Helper()
	// Wrong CoverageKey with non-empty profile -> miss (kills key == check -> true).
	mrInt.loadedCache.CoverageKey = "wrong-key"
	mrInt.loadedCache.CoverageProfile = "mode: set\n"
	if mrInt.cachedCoverageProfile(context.Background()) {
		t.Error("mismatched CoverageKey should miss")
	}

	// Key matches but CoverageProfile == "" -> miss.
	mrInt.loadedCache.CoverageKey = key
	mrInt.loadedCache.CoverageProfile = ""
	if mrInt.cachedCoverageProfile(context.Background()) {
		t.Error("empty CoverageProfile should miss")
	}

	// Key matches + non-empty profile, but parseBytesFunc fails -> miss.
	mrInt.loadedCache.CoverageProfile = "mode: set\n"
	parseBytesFunc = func([]byte) (*coverage.Profile, error) { return nil, boom }
	if mrInt.cachedCoverageProfile(context.Background()) {
		t.Error("parse error should miss")
	}
}

func TestPipelineMeasureBaselineAndPreReadSources(t *testing.T) {
	savePipelineCoverageSeams(t)

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "a.go")
	if err := os.WriteFile(srcPath, []byte("package m\nfunc F() int { return 1 + 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	// measureBaseline: adaptive true ("ceiling") vs false ("timeout") and baseline * coefficient.
	measureBaselineFunc = func(context.Context, string, []string, string, []string) (time.Duration, error) {
		return 2 * time.Second, nil
	}
	for _, tc := range []struct {
		adaptive  bool
		wantLabel string
	}{
		{true, "ceiling"},
		{false, "timeout"},
	} {
		out.Reset()
		mr := &mutationRun{
			cfg:  config.Config{TimeoutCoefficient: 5, AdaptiveTimeout: tc.adaptive},
			term: report.NewTerminal(&out, 0, false, false),
		}
		if err := mr.measureBaseline(context.Background()); err != nil {
			t.Fatalf("measureBaseline: %v", err)
		}
		if mr.testTimeout != 10*time.Second {
			t.Errorf("testTimeout = %v, want 10s", mr.testTimeout)
		}
		if !strings.Contains(out.String(), "Measuring baseline...") || !strings.Contains(out.String(), tc.wantLabel+": 10s") {
			t.Errorf("measureBaseline(%v) out = %q", tc.adaptive, out.String())
		}
	}

	// preReadSources attaches srcCache to mr.hasher.
	pkg := discover.Package{ImportPath: "example.com/m", Dir: dir, GoFiles: []string{"a.go"}}
	h2 := cache.NewHasher(nil, cache.Deps{})
	mr := &mutationRun{pkgs: []discover.Package{pkg}, hasher: h2}
	// Prime memoized hash, then provide different in-memory bytes via preReadSources;
	// SetSrcCache must clear the memoized hash and hash the in-memory bytes instead.
	hashOf := func(h *cache.Hasher) string {
		c := &cache.Cache{}
		c.Update([]mutator.Mutant{{File: srcPath, RelFile: "a.go", Status: mutator.StatusKilled}}, h, dir)
		return c.Entries[0].PkgHash
	}
	oldHash := hashOf(h2)
	if err := mr.preReadSources(map[string]*discover.ParsedFile{
		srcPath: {Src: []byte("package m\nfunc F() int { return 99 }\n")},
	}); err != nil {
		t.Fatal(err)
	}
	newHash := hashOf(h2)
	if oldHash == newHash {
		t.Error("preReadSources did not call mr.hasher.SetSrcCache")
	}
}

func TestPipelineBuildTestMap(t *testing.T) {
	savePipelineCoverageSeams(t)

	var out, errBuf bytes.Buffer
	stderr = &errBuf
	boom := errors.New("boom")

	// buildTestMap: pendingCount == 0 skips.
	called := false
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		called = true
		return nil, boom
	}
	mr := &mutationRun{pendingCount: 0, term: report.NewTerminal(&out, 0, false, false)}
	if err := mr.buildTestMap(context.Background()); err != nil || called {
		t.Errorf("pendingCount=0: err=%v called=%v", err, called)
	}

	// pendingCount == 1 must call buildTestMapFunc (kills 0 -> 1) and fall back without coverpkg.
	out.Reset()
	errBuf.Reset()
	mr = &mutationRun{pendingCount: 1, testMap: &coverage.TestMap{}, term: report.NewTerminal(&out, 0, false, false)}
	if err := mr.buildTestMap(context.Background()); err != nil {
		t.Fatalf("non-coverpkg fallback err = %v", err)
	}
	if mr.testMap != nil || !strings.Contains(errBuf.String(), "warning: per-test coverage map failed") ||
		!strings.Contains(out.String(), "Building per-test coverage map...") || !strings.Contains(out.String(), "skipped") {
		t.Errorf("fallback: testMap=%v errBuf=%q out=%q", mr.testMap, errBuf.String(), out.String())
	}

	// Cancelled ctx returns ctx.Err().
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := mr.buildTestMap(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled buildTestMap err = %v, want context.Canceled", err)
	}

	// Success prints "done" and emits every warning from the TestMap.
	out.Reset()
	errBuf.Reset()
	tmWithWarn := coverage.NewTestMapForTesting(coverage.TestMapFixture{Warnings: []string{"w1", "w2"}})
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return tmWithWarn, nil
	}
	if err := mr.buildTestMap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "done") {
		t.Errorf("buildTestMap success out = %q", out.String())
	}
	if !strings.Contains(errBuf.String(), "warning: per-test coverage map: w1\nwarning: per-test coverage map: w2\n") {
		t.Errorf("buildTestMap warnings stderr = %q", errBuf.String())
	}
}

func savePipelineRunSeams(t *testing.T) (origTCE func(context.Context, tceRunConfig, []mutator.Mutant, func(mutator.Mutant)) int) {
	t.Helper()
	origOut, origErr := stdout, stderr
	origPool, origSave, origSince := runPoolFunc, cacheSaveFunc, timeSinceFunc
	origTCE = runTCEFunc
	t.Cleanup(func() {
		stdout, stderr = origOut, origErr
		runPoolFunc, runTCEFunc, cacheSaveFunc, timeSinceFunc = origPool, origTCE, origSave, origSince
	})
	return origTCE
}

func makeSampleMutantFixture(t *testing.T) (dir, srcPath string, h *cache.Hasher, m1, m2 mutator.Mutant) {
	t.Helper()
	dir = t.TempDir()
	srcPath = filepath.Join(dir, "a.go")
	src := []byte("package m\nfunc F() int { return 1 + 2 }\n")
	if err := os.WriteFile(srcPath, src, 0o644); err != nil {
		t.Fatal(err)
	}
	m1 = mutator.Mutant{File: srcPath, RelFile: "a.go", Line: 2, Col: 25, Type: mutator.ArithmeticBase, StartOffset: 30, EndOffset: 31, Original: "+", Replacement: "-", Status: mutator.StatusPending}
	m2 = mutator.Mutant{File: srcPath, RelFile: "a.go", Line: 2, Col: 23, Type: mutator.IntegerIncrement, StartOffset: 28, EndOffset: 29, Original: "1", Replacement: "2", Status: mutator.StatusPending}
	h = cache.NewHasher(map[string][]byte{srcPath: src}, cache.Deps{})
	return dir, srcPath, h, m1, m2
}

func TestPipelineApplyCacheAndDemoteEquivalents(t *testing.T) {
	savePipelineRunSeams(t)

	dir, _, h, m1, m2 := makeSampleMutantFixture(t)
	var out bytes.Buffer
	c := &cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m"}
	m1Eq := m1
	m1Eq.Status = mutator.StatusEquivalent
	c.Update([]mutator.Mutant{m1Eq}, h, dir)

	// nil loadedCache with empty RunMutantID returns early without panicking.
	mrNilCache := &mutationRun{loadedCache: nil, mutants: []mutator.Mutant{m1}, pendingCount: 1}
	mrNilCache.applyCache()
	if mrNilCache.pendingCount != 1 {
		t.Errorf("nil cache changed pendingCount to %d", mrNilCache.pendingCount)
	}

	// RunMutantID set -> skips cache.
	mr := &mutationRun{
		cfg:          config.Config{RunMutantID: "x"},
		loadedCache:  c,
		hasher:       h,
		mutants:      []mutator.Mutant{m1, m2},
		pendingCount: 2,
		term:         report.NewTerminal(&out, 0, false, false),
	}
	mr.applyCache()
	if mr.pendingCount != 2 || mr.mutants[0].Status != mutator.StatusPending {
		t.Errorf("RunMutantID should bypass cache: pending=%d status=%v", mr.pendingCount, mr.mutants[0].Status)
	}

	// 0 hits -> returns early without Info output.
	out.Reset()
	mr = &mutationRun{
		loadedCache:  &cache.Cache{SchemaVersion: cache.SchemaVersion},
		hasher:       h,
		mutants:      []mutator.Mutant{m1},
		pendingCount: 1,
		term:         report.NewTerminal(&out, 0, false, false),
	}
	mr.applyCache()
	if out.Len() != 0 || mr.pendingCount != 1 {
		t.Errorf("0 hits should not log: out=%q pending=%d", out.String(), mr.pendingCount)
	}

	// 1 hit out of 3 pending with DetectEquivalent=false -> pendingCount becomes 2 (kills -= -> += and -= -> =),
	// EQUIVALENT demoted to LIVED.
	out.Reset()
	mr = &mutationRun{
		loadedCache:  c,
		hasher:       h,
		mutants:      []mutator.Mutant{m1, m2},
		pendingCount: 3,
		term:         report.NewTerminal(&out, 0, false, false),
	}
	mr.applyCache()
	if mr.pendingCount != 2 || mr.mutants[0].Status != mutator.StatusLived {
		t.Errorf("applyCache demote: pending=%d status=%v", mr.pendingCount, mr.mutants[0].Status)
	}

	// DetectEquivalent=true keeps EQUIVALENT.
	mr = &mutationRun{
		cfg:          config.Config{DetectEquivalent: true},
		loadedCache:  c,
		hasher:       h,
		mutants:      []mutator.Mutant{m1, m2},
		pendingCount: 2,
		term:         report.NewTerminal(&out, 0, false, false),
	}
	mr.applyCache()
	if mr.mutants[0].Status != mutator.StatusEquivalent {
		t.Errorf("DetectEquivalent=true should preserve EQUIVALENT, got %v", mr.mutants[0].Status)
	}

	// demoteEquivalents visits all elements (kills range break).
	ms := []mutator.Mutant{{Status: mutator.StatusKilled}, {Status: mutator.StatusEquivalent}}
	demoteEquivalents(ms)
	if ms[0].Status != mutator.StatusKilled || ms[1].Status != mutator.StatusLived {
		t.Errorf("demoteEquivalents = %+v", ms)
	}
}

func TestPipelineCheckpoint(t *testing.T) {
	savePipelineRunSeams(t)

	dir, _, h, m1, _ := makeSampleMutantFixture(t)
	var errBuf bytes.Buffer
	stderr = &errBuf

	m1Eq := m1
	m1Eq.Status = mutator.StatusEquivalent

	saves := 0
	var saveErr error
	cacheSaveFunc = func(*cache.Cache, string) error {
		saves++
		return saveErr
	}
	mr := &mutationRun{loadedCache: nil}
	mr.checkpoint(true)
	if saves != 0 {
		t.Error("nil cache should not save")
	}

	mr = &mutationRun{
		cfg:         config.Config{Cache: "c.json", CheckpointInterval: 0},
		loadedCache: &cache.Cache{},
		hasher:      h,
		projectDir:  dir,
		mutants:     []mutator.Mutant{m1Eq},
	}
	mr.checkpoint(false) // interval == 0 skips when !force (kills <= -> <)
	if saves != 0 {
		t.Error("interval=0 force=false should not save")
	}
	mr.cfg.CheckpointInterval = -1
	mr.checkpoint(false)
	if saves != 0 {
		t.Error("interval=-1 force=false should not save")
	}
	mr.cfg.CheckpointInterval = 0
	mr.checkpoint(true) // force=true saves even with interval=0
	if saves != 1 || len(mr.loadedCache.Entries) != 1 {
		t.Errorf("force=true should update and save: saves=%d entries=%d", saves, len(mr.loadedCache.Entries))
	}

	// Exact boundary: timeSinceFunc == CheckpointInterval (1ns) must save (kills < -> <= and 0 -> 1).
	saves = 0
	mr.cfg.CheckpointInterval = 1
	timeSinceFunc = func(time.Time) time.Duration { return 1 }
	mr.lastCheckpoint = time.Time{}
	mr.checkpoint(false)
	if saves != 1 || mr.lastCheckpoint.IsZero() {
		t.Errorf("exact boundary should save and update lastCheckpoint: saves=%d ts=%v", saves, mr.lastCheckpoint)
	}
	// Below interval must skip.
	saves = 0
	timeSinceFunc = func(time.Time) time.Duration { return 0 }
	mr.checkpoint(false)
	if saves != 0 {
		t.Error("below interval should skip")
	}
	// Save error warns on stderr and does NOT update lastCheckpoint.
	errBuf.Reset()
	saveErr = errors.New("disk full")
	mr.lastCheckpoint = time.Time{}
	timeSinceFunc = func(time.Time) time.Duration { return 10 }
	mr.checkpoint(false)
	if !strings.Contains(errBuf.String(), "warning: writing cache") || !mr.lastCheckpoint.IsZero() {
		t.Errorf("save error: stderr=%q lastCheckpoint=%v", errBuf.String(), mr.lastCheckpoint)
	}
}

func TestPipelineRunMutantsAndCoverageStamping(t *testing.T) {
	savePipelineRunSeams(t)

	dir, _, h, m1, _ := makeSampleMutantFixture(t)
	var out bytes.Buffer
	saves := 0
	cacheSaveFunc = func(*cache.Cache, string) error {
		saves++
		return nil
	}
	timeSinceFunc = func(time.Time) time.Duration { return time.Hour }
	runPoolFunc = func(_ context.Context, _ poolRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) {
		mutants[0].Status = mutator.StatusLived
		onResult(mutants[0])
	}
	runTCEFunc = func(_ context.Context, _ tceRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) int {
		mutants[0].Status = mutator.StatusEquivalent
		onResult(mutants[0])
		return 1
	}

	mr := &mutationRun{
		cfg:          config.Config{Cache: "c.json", CheckpointInterval: time.Second, DetectEquivalent: true, Verbose: true},
		loadedCache:  &cache.Cache{},
		hasher:       h,
		projectDir:   dir,
		mutants:      []mutator.Mutant{m1},
		pendingCount: 1,
		coverageKey:  "k1",
		profileBytes: []byte("mode: set\n"),
		term:         report.NewTerminal(&out, 0, true, false),
	}
	mr.runMutants(context.Background())
	// saves: 1 from pool onResult, 1 from TCE onResult, 1 from final flush = 3.
	if saves != 3 {
		t.Errorf("runMutants saves = %d, want 3", saves)
	}
	if mr.loadedCache.CoverageKey != "k1" || mr.loadedCache.CoverageProfile != "mode: set\n" {
		t.Errorf("coverage not stamped into cache: key=%q prof=%q", mr.loadedCache.CoverageKey, mr.loadedCache.CoverageProfile)
	}
	if !strings.Contains(out.String(), "[1/1]") || !strings.Contains(out.String(), "Detecting equivalent mutants...") || !strings.Contains(out.String(), "1 equivalent") {
		t.Errorf("runMutants stdout = %q", out.String())
	}

	// coverFromCache=true must NOT overwrite CoverageProfile with nil profileBytes.
	mr.loadedCache.CoverageProfile = "kept"
	mr.coverFromCache = true
	mr.profileBytes = nil
	mr.runMutants(context.Background())
	if mr.loadedCache.CoverageProfile != "kept" {
		t.Errorf("coverFromCache=true overwrote profile: %q", mr.loadedCache.CoverageProfile)
	}
	// Empty coverageKey must NOT overwrite CoverageKey.
	mr.coverFromCache = false
	mr.coverageKey = ""
	mr.loadedCache.CoverageKey = "old"
	mr.runMutants(context.Background())
	if mr.loadedCache.CoverageKey != "old" {
		t.Errorf("empty coverageKey overwrote key: %q", mr.loadedCache.CoverageKey)
	}

	// nil loadedCache with non-empty coverageKey must NOT panic (kills mr.loadedCache != nil -> true).
	mrNoCache := &mutationRun{
		mutants:      []mutator.Mutant{m1},
		coverageKey:  "k1",
		profileBytes: []byte("mode: set\n"),
		term:         report.NewTerminal(&out, 0, false, false),
	}
	mrNoCache.runMutants(context.Background())

	// Seeded lastCheckpoint suppresses immediate periodic checkpoint during pool.Run
	// (kills STATEMENT_REMOVE on mr.lastCheckpoint = time.Now()).
	saves = 0
	timeSinceFunc = time.Since
	mrSeed := &mutationRun{
		cfg:          config.Config{Cache: "c.json", CheckpointInterval: time.Hour},
		loadedCache:  &cache.Cache{},
		hasher:       h,
		projectDir:   dir,
		mutants:      []mutator.Mutant{m1},
		pendingCount: 1,
		term:         report.NewTerminal(&out, 0, false, false),
	}
	mrSeed.runMutants(context.Background())
	if saves != 1 {
		t.Errorf("seeded lastCheckpoint should only flush once at end, got %d saves", saves)
	}
}

func TestPipelineRunMutantsTTYAndDefaultTCE(t *testing.T) {
	origTCE := savePipelineRunSeams(t)

	_, _, _, m1, _ := makeSampleMutantFixture(t)

	// TTY heartbeat + FinishProgress: StartHeartbeat paints idle line, StopHeartbeat emits \r\033[K,
	// FinishProgress ends the bar line with \n before DetectEquivalent phase.
	var ttyOut ttyBuffer
	runPoolFunc = func(_ context.Context, _ poolRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) {
		// Wait briefly so the heartbeat paints its immediate 0s frame; no onResult so
		// StopHeartbeat at line 705 (not OnResult) is what clears the heartbeat line.
		time.Sleep(15 * time.Millisecond)
		if strings.Contains(ttyOut.String(), "\r\033[K") {
			t.Errorf("heartbeat was stopped before pool ran (DEFER_REMOVE): %q", ttyOut.String())
		}
		mutants[0].Status = mutator.StatusLived
		_ = onResult
	}
	runTCEFunc = func(ctx context.Context, _ tceRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) int {
		if ctx == nil {
			t.Error("runTCEFunc received nil context")
		}
		mutants[0].Status = mutator.StatusEquivalent
		onResult(mutants[0])
		return 1
	}
	mrTTY := &mutationRun{
		cfg:          config.Config{DetectEquivalent: true},
		mutants:      []mutator.Mutant{m1},
		pendingCount: 1,
		term:         report.NewTerminal(&ttyOut, 0, false, false),
	}
	mrTTY.runMutants(context.Background())
	ttyStr := ttyOut.String()
	if !strings.Contains(ttyStr, "(compiling)") {
		t.Errorf("expected StartHeartbeat '(compiling)' line, got %q", ttyStr)
	}
	clearIdx := strings.Index(ttyStr, "\r\033[K")
	eqIdx := strings.Index(ttyStr, "Detecting equivalent")
	if clearIdx < 0 || eqIdx <= 0 || clearIdx > eqIdx {
		t.Errorf("expected StopHeartbeat clear-to-EOL before equivalence phase, got %q", ttyStr)
	}
	if ttyStr[eqIdx-1] != '\n' {
		t.Errorf("expected FinishProgress newline before equivalence phase, got %q", ttyStr)
	}

	// Real default runTCEFunc returns equivalent count (kills default closure RETURN_ZERO).
	tceDir := t.TempDir()
	tceSrc := []byte("package tcet\n\nfunc Zero(x int) int { return x + 0 }\n")
	tceFile := filepath.Join(tceDir, "z.go")
	if err := os.WriteFile(filepath.Join(tceDir, "go.mod"), []byte("module tcet\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tceFile, tceSrc, 0o644); err != nil {
		t.Fatal(err)
	}
	plus := bytes.IndexByte(tceSrc, '+')
	tceMutants := []mutator.Mutant{{
		Type: mutator.ArithmeticBase, File: tceFile, Pkg: "tcet",
		Original: "+", Replacement: "-", StartOffset: plus, EndOffset: plus + 1,
		Status: mutator.StatusLived,
	}}
	eq := origTCE(context.Background(), tceRunConfig{
		projectDir: tceDir,
		srcCache:   map[string][]byte{tceFile: tceSrc},
		workers:    1,
		tmpDir:     t.TempDir(),
	}, tceMutants, nil)
	if eq != 1 {
		t.Errorf("default runTCEFunc eq = %d, want 1", eq)
	}
}

func TestPipelineWriteReports(t *testing.T) {
	savePipelineRunSeams(t)

	dir, srcPath, _, _, _ := makeSampleMutantFixture(t)
	var out bytes.Buffer
	stdout = &out
	repDir := t.TempDir()

	mr := &mutationRun{
		cfg:        config.Config{Output: filepath.Join(repDir, "r.json")},
		opts:       runOptions{strykerOutput: filepath.Join(repDir, "s.json"), htmlOutput: filepath.Join(repDir, "h.html"), annotations: "github"},
		projectDir: dir,
		goModule:   "example.com/m",
		mutants:    []mutator.Mutant{{File: srcPath, RelFile: "a.go", Line: 2, Col: 25, Original: "+", Replacement: "-", Status: mutator.StatusLived, StableID: "id1"}},
		coverStart: time.Now(),
		term:       report.NewTerminal(&out, 0, false, false),
	}
	if _, err := mr.writeReports(); err != nil {
		t.Fatalf("writeReports all: %v", err)
	}
	if !strings.Contains(out.String(), "Efficacy:") || !strings.Contains(out.String(), "Report:") ||
		!strings.Contains(out.String(), "Stryker report:") || !strings.Contains(out.String(), "HTML report:") ||
		!strings.Contains(out.String(), "::warning ") {
		t.Errorf("writeReports stdout missing sections:\n%s", out.String())
	}
	// Stryker-only and HTML-only (kills || -> && and both EXPRESSION_REMOVE).
	mr.opts.htmlOutput = ""
	mr.opts.annotations = ""
	if _, err := mr.writeReports(); err != nil {
		t.Fatalf("stryker only: %v", err)
	}
	mr.opts.strykerOutput = ""
	mr.opts.htmlOutput = filepath.Join(repDir, "h2.html")
	if _, err := mr.writeReports(); err != nil {
		t.Fatalf("html only: %v", err)
	}

	assertWriteReportsErrors(t, mr, dir, srcPath, repDir)
}

func assertWriteReportsErrors(t *testing.T, mr *mutationRun, dir, srcPath, repDir string) {
	t.Helper()
	mr.cfg.Output = repDir // directory -> write error
	if _, err := mr.writeReports(); err == nil || errors.Unwrap(err) == nil {
		t.Errorf("JSON write err = %v", err)
	}
	mr.cfg.Output = filepath.Join(repDir, "r2.json")
	mr.opts.strykerOutput = filepath.Join(repDir, "s2.json")
	mr.opts.htmlOutput = ""
	mr.mutants = []mutator.Mutant{{File: filepath.Join(dir, "missing.go"), RelFile: "missing.go", Line: 1, Col: 1, Status: mutator.StatusKilled}}
	if _, err := mr.writeReports(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("EncodeStryker err = %v, want wrapped ErrNotExist", err)
	}
	mr.mutants[0].File = srcPath
	mr.opts.strykerOutput = repDir // directory -> WriteStrykerBytes error
	if _, err := mr.writeReports(); err == nil || errors.Unwrap(err) == nil {
		t.Errorf("WriteStrykerBytes err = %v", err)
	}
	mr.opts.strykerOutput = ""
	mr.opts.htmlOutput = repDir // directory -> WriteHTMLBytes error
	if _, err := mr.writeReports(); err == nil || errors.Unwrap(err) == nil {
		t.Errorf("WriteHTMLBytes err = %v", err)
	}
	mr.opts.htmlOutput = ""
	mr.opts.annotations = "github"
	mr.mutants[0].Status = mutator.StatusLived
	boom := errors.New("annot boom")
	stdout = failingWriter{err: boom}
	if _, err := mr.writeReports(); !errors.Is(err, boom) {
		t.Errorf("WriteGitHubAnnotations err = %v, want %v", err, boom)
	}
}

func TestPipelineCheckThresholds(t *testing.T) {
	savePipelineRunSeams(t)

	var errBuf bytes.Buffer
	stderr = &errBuf

	// warnInfraErrors
	mr := &mutationRun{}
	if err := mr.checkThresholds(&report.Report{MutantsInfraError: 1, MutantsTotal: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBuf.String(), "ended in INFRA ERROR") {
		t.Errorf("expected infra warning, got %q", errBuf.String())
	}

	// runTarget KILLED & LIVED pass; TIMED OUT fails.
	for _, st := range []mutator.MutantStatus{mutator.StatusKilled, mutator.StatusLived} {
		target := mutator.Mutant{Status: st}
		mr = &mutationRun{runTarget: &target}
		if err := mr.checkThresholds(&report.Report{}); err != nil {
			t.Errorf("runTarget status %v should pass, got %v", st, err)
		}
	}
	toTarget := mutator.Mutant{Status: mutator.StatusTimedOut}
	mr = &mutationRun{cfg: config.Config{RunMutantID: "id1"}, runTarget: &toTarget}
	if err := mr.checkThresholds(&report.Report{}); err == nil || !strings.Contains(err.Error(), "produced no verdict") {
		t.Errorf("runTarget TIMED OUT err = %v", err)
	}

	// Zero denominators skip with stderr notice; threshold=0.5 kills 0 -> 1.
	errBuf.Reset()
	mr = &mutationRun{opts: runOptions{thresholdEfficacy: 0.5, thresholdMcover: 0.5}}
	if err := mr.checkThresholds(&report.Report{}); err != nil {
		t.Errorf("zero denom should skip: %v", err)
	}
	if !strings.Contains(errBuf.String(), "--threshold-efficacy not evaluated") ||
		!strings.Contains(errBuf.String(), "--threshold-mcover not evaluated") {
		t.Errorf("zero denom stderr = %q", errBuf.String())
	}

	assertThresholdBoundaries(t, &errBuf)
}

func assertThresholdBoundaries(t *testing.T, errBuf *bytes.Buffer) {
	t.Helper()
	// Efficacy fail prints exact mcover: 1 killed + 1 lived + 2 not covered => mcover = 2/4*100 = 50.00%, efficacy = 50.00%.
	mr := &mutationRun{opts: runOptions{thresholdEfficacy: 60}}
	err := mr.checkThresholds(&report.Report{MutantsKilled: 1, MutantsLived: 1, MutantsNotCovered: 2, TestEfficacy: 50})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitCodeEfficacy || !strings.Contains(err.Error(), "mutant coverage: 50.00%") {
		t.Errorf("efficacy fail err = %v", err)
	}
	// Exact boundary: TestEfficacy == thresholdEfficacy passes (kills < -> <=).
	mr = &mutationRun{opts: runOptions{thresholdEfficacy: 50, thresholdMcover: 50}}
	if err := mr.checkThresholds(&report.Report{MutantsKilled: 1, MutantsLived: 1, MutantsNotCovered: 2, TestEfficacy: 50}); err != nil {
		t.Errorf("exact boundary should pass: %v", err)
	}
	// 1 tested (0 lived) + 0 not covered -> mcover=100% (kills tested == 0 -> == 1 and mcoverDenom == 0 -> == 1).
	mr = &mutationRun{opts: runOptions{thresholdEfficacy: 50, thresholdMcover: 50}}
	errBuf.Reset()
	if err := mr.checkThresholds(&report.Report{MutantsKilled: 1, TestEfficacy: 100}); err != nil || errBuf.Len() != 0 {
		t.Errorf("single tested mutant: err=%v stderr=%q", err, errBuf.String())
	}
	// Threshold == 0 does NOT warn on zero denom (kills threshold > 0 -> >= 0 and > -1).
	mr = &mutationRun{opts: runOptions{thresholdEfficacy: 0, thresholdMcover: 0}}
	errBuf.Reset()
	if err := mr.checkThresholds(&report.Report{}); err != nil || errBuf.Len() != 0 {
		t.Errorf("zero threshold should not warn: err=%v stderr=%q", err, errBuf.String())
	}
	// mcover fail: 1 killed + 1 not covered => 50% < 60%.
	mr = &mutationRun{opts: runOptions{thresholdMcover: 60}}
	err = mr.checkThresholds(&report.Report{MutantsKilled: 1, MutantsNotCovered: 1, TestEfficacy: 100})
	if !errors.As(err, &ee) || ee.code != exitCodeMutantCoverage || !strings.Contains(err.Error(), "50.00%") {
		t.Errorf("mcover fail err = %v", err)
	}
}

func TestPipelineLoadBaselineInSetup(t *testing.T) {
	savePipelineSetupSeams(t)
	origBaseLoad := baselineLoadFunc
	t.Cleanup(func() { baselineLoadFunc = origBaseLoad })

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf
	getwdFunc = func() (string, error) { return dir, nil }
	goRootFunc = func(context.Context, string) (string, error) { return "/goroot", nil }

	// Missing file in check mode -> exit 2 usage error naming --baseline-update.
	loadCalls := 0
	baselineLoadFunc = func(path, _ string) (*report.Baseline, error) {
		loadCalls++
		return nil, os.ErrNotExist
	}
	mr := &mutationRun{cfg: config.Config{Baseline: "b.json", Workers: 1}}
	err := mr.setup(context.Background())
	if err == nil || exitCodeForError(err) != exitCodeUsageError || !strings.Contains(err.Error(), "--baseline-update") {
		t.Errorf("missing baseline check mode err = %v (code=%d)", err, exitCodeForError(err))
	}

	// Dry-run skips baseline loading even when --baseline is set.
	loadCalls = 0
	mr = &mutationRun{cfg: config.Config{Baseline: "b.json", DryRun: true, Workers: 1}}
	if err := mr.setup(context.Background()); err != nil {
		t.Fatalf("dry-run with missing baseline: %v", err)
	}
	if loadCalls != 0 {
		t.Errorf("dry-run should not load baseline, got %d calls", loadCalls)
	}

	// Missing file in update mode -> bootstrap succeeds with baselineExists=false.
	mr = &mutationRun{
		cfg:  config.Config{Baseline: "b.json", Workers: 1},
		opts: runOptions{baselineUpdate: true},
	}
	if err := mr.setup(context.Background()); err != nil {
		t.Fatalf("missing baseline update mode: %v", err)
	}
	if mr.baselineExists || mr.loadedBaseline != nil {
		t.Errorf("bootstrap state = exists:%v loaded:%v, want false/nil", mr.baselineExists, mr.loadedBaseline)
	}

	// Corrupt/invalid baseline fails with exit 2 in both modes.
	baselineLoadFunc = func(_, _ string) (*report.Baseline, error) {
		return nil, errors.New("unsupported schema_version 99")
	}
	mr = &mutationRun{
		cfg:  config.Config{Baseline: "b.json", Workers: 1},
		opts: runOptions{baselineUpdate: true},
	}
	err = mr.setup(context.Background())
	if err == nil || exitCodeForError(err) != exitCodeUsageError {
		t.Errorf("corrupt baseline err = %v (code=%d), want exit 2", err, exitCodeForError(err))
	}

	// Valid baseline sets baselineExists=true.
	wantBase := &report.Baseline{SchemaVersion: report.BaselineSchemaVersion, GoModule: "example.com/m"}
	baselineLoadFunc = func(_, _ string) (*report.Baseline, error) { return wantBase, nil }
	mr = &mutationRun{cfg: config.Config{Baseline: "b.json", Workers: 1}}
	if err := mr.setup(context.Background()); err != nil {
		t.Fatalf("valid baseline setup: %v", err)
	}
	if !mr.baselineExists || mr.loadedBaseline != wantBase {
		t.Errorf("valid baseline state = exists:%v loaded:%v", mr.baselineExists, mr.loadedBaseline)
	}
}

func TestPipelineEvaluateBaseline(t *testing.T) {
	dir := t.TempDir()
	subDir := filepath.Join(dir, "sub")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(dir, "a.go"),
		filepath.Join(dir, "b.go"),
		filepath.Join(subDir, "c.go"),
		filepath.Join(dir, "keep.go"),
		filepath.Join(dir, "gen.go"),
	} {
		if err := os.WriteFile(p, []byte("package m\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keepFile := filepath.Join(dir, "keep.go")
	excluder, err := discover.NewExcluder([]string{`gen\.go$`})
	if err != nil {
		t.Fatal(err)
	}

	// relSlashPath handles both normal paths and error fallback (relative root vs abs path).
	if got := relSlashPath(dir, keepFile); got != "keep.go" {
		t.Errorf("relSlashPath = %q, want keep.go", got)
	}
	if got := relSlashPath("rel/root", keepFile); got != filepath.ToSlash(keepFile) {
		t.Errorf("relSlashPath fallback = %q, want %q", got, filepath.ToSlash(keepFile))
	}

	// Bootstrap (loadedBaseline == nil): all LIVED mutants become New.
	mr := &mutationRun{
		projectDir: dir,
		goModule:   "example.com/m",
		cfg:        config.Config{Baseline: "b.json"},
		pkgs: []discover.Package{
			{Dir: dir, GoFiles: []string{"a.go", "b.go"}},
			{Dir: subDir, GoFiles: []string{"c.go"}},
		},
		mutants: []mutator.Mutant{
			{StableID: "a.go:F:ARITHMETIC_BASE#1", File: filepath.Join(dir, "a.go"), Status: mutator.StatusLived},
		},
	}
	mr.evaluateBaseline()
	if mr.baselineDiff == nil || len(mr.baselineDiff.New) != 1 || mr.baselineDiff.Total != 0 {
		t.Fatalf("bootstrap evaluateBaseline diff = %+v", mr.baselineDiff)
	}

	// Full scope with:
	// - in-scope unmatched entries for existing files a.go, b.go, sub/c.go (must be Resolved, pinning inScopeBaselineFiles loops)
	// - out-of-scope existing file keep.go (must be Preserved, pinning FileExists == nil)
	// - out-of-scope excluded file gen.go (must be Resolved via excluder)
	// - out-of-scope deleted file deleted.go (must be Resolved via os.Stat)
	mr.filters.excluder = excluder
	mr.loadedBaseline = &report.Baseline{
		SchemaVersion: report.BaselineSchemaVersion,
		GoModule:      "example.com/m",
		Entries: []report.BaselineEntry{
			{ID: "a.go:F:ARITHMETIC_BASE#1"},
			{ID: "a.go:Old:BRANCH_IF#1"},
			{ID: "b.go:Old:BRANCH_IF#1"},
			{ID: "sub/c.go:Old:BRANCH_IF#1"},
			{ID: "keep.go:K:BRANCH_IF#1"},
			{ID: "gen.go:G:BRANCH_IF#1"},
			{ID: "deleted.go:D:BRANCH_IF#1"},
		},
	}
	mr.evaluateBaseline()
	if len(mr.baselineDiff.Matched) != 1 {
		t.Errorf("Matched = %+v, want 1", mr.baselineDiff.Matched)
	}
	if len(mr.baselineDiff.Preserved) != 1 || mr.baselineDiff.Preserved[0].ID != "keep.go:K:BRANCH_IF#1" {
		t.Errorf("Preserved = %+v, want [keep.go:K:BRANCH_IF#1]", mr.baselineDiff.Preserved)
	}
	assertBaselineEntryIDs(t, "Resolved", mr.baselineDiff.Resolved, []string{
		"a.go:Old:BRANCH_IF#1",
		"b.go:Old:BRANCH_IF#1",
		"deleted.go:D:BRANCH_IF#1",
		"gen.go:G:BRANCH_IF#1",
		"sub/c.go:Old:BRANCH_IF#1",
	})

	// PartialScope (--changed-since and --run-mutant-id): untouched entries stay
	// Preserved while an explicitly killed entry is marked Resolved.
	mr.mutants = append(mr.mutants, mutator.Mutant{
		StableID: "a.go:Old:BRANCH_IF#1", File: filepath.Join(dir, "a.go"), Status: mutator.StatusKilled,
	})
	mr.cfg.ChangedSince = "main"
	mr.evaluateBaseline()
	assertBaselineEntryIDs(t, "ChangedSince Resolved", mr.baselineDiff.Resolved, []string{"a.go:Old:BRANCH_IF#1"})

	mr.cfg.ChangedSince = ""
	mr.cfg.RunMutantID = "a.go:Old:BRANCH_IF#1"
	mr.evaluateBaseline()
	assertBaselineEntryIDs(t, "RunMutantID Resolved", mr.baselineDiff.Resolved, []string{"a.go:Old:BRANCH_IF#1"})
}

func assertBaselineEntryIDs(t *testing.T, label string, entries []report.BaselineEntry, want []string) {
	t.Helper()
	got := make([]string, len(entries))
	for i, e := range entries {
		got[i] = e.ID
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func TestPipelineEvaluateBaselineMutatorFiltersAndSuppressed(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.go")
	if err := os.WriteFile(aPath, []byte("package m\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// --only preserves baseline entries for mutator types outside the enabled set
	// (using 2 enabled types to pin loop iteration in enabledBaselineTypes), and
	// mr.suppressed (2 entries) prevents Phase-2 rename hijacking of suppressed entries.
	mr := &mutationRun{
		projectDir:      dir,
		goModule:        "example.com/m",
		cfg:             config.Config{Baseline: "b.json", Only: []string{"ARITHMETIC_BASE", "RETURN_ZERO"}},
		enabledMutators: mutator.NewRegistry().EnabledMutators([]string{"ARITHMETIC_BASE", "RETURN_ZERO"}, nil),
		pkgs:            []discover.Package{{Dir: dir, GoFiles: []string{"a.go"}}},
		loadedBaseline: &report.Baseline{
			SchemaVersion: report.BaselineSchemaVersion,
			GoModule:      "example.com/m",
			Entries: []report.BaselineEntry{
				{ID: "a.go:KeepBranch:BRANCH_IF#1", Original: "ok", Replacement: "true"},
				{ID: "a.go:GoneZero:RETURN_ZERO#1", Original: "x", Replacement: "0"},
				{ID: "a.go:SuppressedOld:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "a.go:SuppressedSecond:ARITHMETIC_BASE#1", Original: "*", Replacement: "/"},
			},
		},
		mutants: []mutator.Mutant{
			{StableID: "a.go:BrandNew:ARITHMETIC_BASE#1", File: aPath, Original: "+", Replacement: "-", Status: mutator.StatusLived},
			{StableID: "a.go:BrandNew2:ARITHMETIC_BASE#1", File: aPath, Original: "*", Replacement: "/", Status: mutator.StatusLived},
		},
		suppressed: []discover.Suppression{
			{Mutant: mutator.Mutant{StableID: "a.go:SuppressedOld:ARITHMETIC_BASE#1"}, Reason: "directive"},
			{Mutant: mutator.Mutant{StableID: "a.go:SuppressedSecond:ARITHMETIC_BASE#1"}, Reason: "exclude-calls"},
		},
	}
	mr.evaluateBaseline()
	assertBaselineEntryIDs(t, "--only Preserved", mr.baselineDiff.Preserved, []string{"a.go:KeepBranch:BRANCH_IF#1"})
	if len(mr.baselineDiff.Resolved) != 3 {
		t.Errorf("--only/suppressed Resolved = %+v, want 3 (GoneZero + 2 suppressed)", mr.baselineDiff.Resolved)
	}
	if len(mr.baselineDiff.New) != 2 {
		t.Errorf("suppressed hijack check New = %+v, want 2", mr.baselineDiff.New)
	}
	if len(mr.baselineDiff.ChurnMatches) != 0 {
		t.Errorf("suppressed entry should not churn-match, got %+v", mr.baselineDiff.ChurnMatches)
	}

	// --disable also preserves baseline entries for disabled mutator types
	// while resolving entries for enabled types.
	mr.cfg.Only = nil
	mr.cfg.Disable = []string{"BRANCH_IF"}
	mr.enabledMutators = mutator.NewRegistry().EnabledMutators(nil, mr.cfg.Disable)
	mr.suppressed = nil
	mr.mutants = nil
	mr.evaluateBaseline()
	assertBaselineEntryIDs(t, "--disable Preserved", mr.baselineDiff.Preserved, []string{"a.go:KeepBranch:BRANCH_IF#1"})
	if len(mr.baselineDiff.Resolved) != 3 {
		t.Errorf("--disable Resolved = %+v, want 3 enabled-type entries", mr.baselineDiff.Resolved)
	}
}

func TestPipelineWriteReportsBaseline(t *testing.T) {
	dir := t.TempDir()
	surv := mutator.Mutant{
		ID: 1, StableID: "a.go:F:ARITHMETIC_BASE#1", Type: mutator.ArithmeticBase,
		RelFile: "a.go", Line: 5, Col: 3, Original: "+", Replacement: "-", Status: mutator.StatusLived,
	}

	cases := []struct {
		name            string
		diff            *report.BaselineDiff
		baselineExists  bool
		baselineUpdate  bool
		baselineForce   bool
		wantBaseline    bool
		wantNewSection  bool
		wantRecheckHint bool
	}{
		{
			name:            "no baseline",
			wantRecheckHint: true,
		},
		{
			name:            "bootstrap suppresses new survivors list and recheck hint",
			diff:            &report.BaselineDiff{Path: "b.json", New: []mutator.Mutant{surv}, MatchedIDs: map[string]bool{}},
			baselineExists:  false,
			baselineUpdate:  true,
			wantBaseline:    true,
			wantNewSection:  false,
			wantRecheckHint: false,
		},
		{
			name:            "existing baseline with 0 new",
			diff:            &report.BaselineDiff{Path: "b.json", Matched: []mutator.Mutant{surv}, MatchedIDs: map[string]bool{surv.StableID: true}},
			baselineExists:  true,
			wantBaseline:    true,
			wantNewSection:  false,
			wantRecheckHint: false,
		},
		{
			name:            "existing baseline check mode with 1 new",
			diff:            &report.BaselineDiff{Path: "b.json", New: []mutator.Mutant{surv}, MatchedIDs: map[string]bool{}},
			baselineExists:  true,
			wantBaseline:    true,
			wantNewSection:  true,
			wantRecheckHint: true,
		},
		{
			name: "existing baseline check mode with auto-refreshable churn shows list and recheck hint",
			diff: &report.BaselineDiff{
				Path:         "b.json",
				New:          []mutator.Mutant{surv},
				ChurnMatches: []report.BaselineChurnMatch{{OldID: "a.go:init:ARITHMETIC_BASE#1", NewID: surv.StableID, Reason: "repeated-decl-shift"}},
				MatchedIDs:   map[string]bool{},
			},
			baselineExists:  true,
			wantBaseline:    true,
			wantNewSection:  true,
			wantRecheckHint: true,
		},
		{
			name: "refused update with function-renamed shows list and recheck hint",
			diff: &report.BaselineDiff{
				Path:         "b.json",
				New:          []mutator.Mutant{surv},
				ChurnMatches: []report.BaselineChurnMatch{{OldID: "a.go:Old:ARITHMETIC_BASE#1", NewID: surv.StableID, Reason: "function-renamed"}},
				MatchedIDs:   map[string]bool{},
			},
			baselineExists:  true,
			baselineUpdate:  true,
			wantBaseline:    true,
			wantNewSection:  true,
			wantRecheckHint: true,
		},
		{
			name:            "forced update suppresses list and recheck hint",
			diff:            &report.BaselineDiff{Path: "b.json", New: []mutator.Mutant{surv}, MatchedIDs: map[string]bool{}},
			baselineExists:  true,
			baselineUpdate:  true,
			baselineForce:   true,
			wantBaseline:    true,
			wantNewSection:  false,
			wantRecheckHint: false,
		},
		{
			name: "auto-refreshable churn-only update suppresses list and recheck hint",
			diff: &report.BaselineDiff{
				Path:         "b.json",
				New:          []mutator.Mutant{surv},
				ChurnMatches: []report.BaselineChurnMatch{{OldID: "a.go:F:ARITHMETIC_BASE#2", NewID: surv.StableID, Reason: "ordinal-shift"}},
				MatchedIDs:   map[string]bool{},
			},
			baselineExists:  true,
			baselineUpdate:  true,
			wantBaseline:    true,
			wantNewSection:  false,
			wantRecheckHint: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			mr := &mutationRun{
				cfg:            config.Config{Output: filepath.Join(dir, "report.json")},
				opts:           runOptions{baselineUpdate: tc.baselineUpdate, baselineForce: tc.baselineForce},
				goModule:       "example.com/m",
				term:           report.NewTerminal(&out, 0, false, false),
				mutants:        []mutator.Mutant{surv},
				baselineDiff:   tc.diff,
				baselineExists: tc.baselineExists,
			}
			r, err := mr.writeReports()
			if err != nil {
				t.Fatalf("writeReports: %v", err)
			}
			if (r.Baseline != nil) != tc.wantBaseline {
				t.Errorf("r.Baseline != nil is %v, want %v", r.Baseline != nil, tc.wantBaseline)
			}
			gotNew := strings.Contains(out.String(), "New surviving mutants (1):")
			if gotNew != tc.wantNewSection {
				t.Errorf("new survivors section = %v, want %v; out:\n%s", gotNew, tc.wantNewSection, out.String())
			}
			gotHint := strings.Contains(out.String(), "Re-check a survivor:")
			if gotHint != tc.wantRecheckHint {
				t.Errorf("recheck hint = %v, want %v; out:\n%s", gotHint, tc.wantRecheckHint, out.String())
			}
		})
	}
}

func TestPipelineCheckBaselineCheckMode(t *testing.T) {
	savePipelineRunSeams(t)
	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	surv1 := mutator.Mutant{StableID: "a.go:F:ARITHMETIC_BASE#1", Type: mutator.ArithmeticBase, RelFile: "a.go", Original: "+", Replacement: "-", Status: mutator.StatusLived}
	surv2 := mutator.Mutant{StableID: "a.go:F:BRANCH_IF#1", Type: mutator.BranchIf, RelFile: "a.go", Original: "ok", Replacement: "true", Status: mutator.StatusLived}

	// New survivors -> exit 10 + tailored churn hints on stderr.
	mr := &mutationRun{
		cfg:            config.Config{Baseline: "b.json"},
		goModule:       "example.com/m",
		term:           report.NewTerminal(&out, 0, false, false),
		baselineExists: true,
		baselineDiff: &report.BaselineDiff{
			Path:    "b.json",
			Total:   2,
			Matched: []mutator.Mutant{surv1},
			New:     []mutator.Mutant{surv2},
			ChurnMatches: []report.BaselineChurnMatch{
				{OldID: "a.go:OldF:ARITHMETIC_BASE#1", NewID: surv1.StableID, Reason: "function-renamed"},
				{OldID: "a.go:F:ARITHMETIC_BASE#2", NewID: "a.go:F:ARITHMETIC_BASE#3", Reason: "ordinal-shift"},
			},
		},
	}
	err := mr.checkThresholds(&report.Report{MutantsLived: 2})
	if err == nil || exitCodeForError(err) != exitCodeEfficacy || !strings.Contains(err.Error(), "1 new surviving mutant") {
		t.Errorf("check mode new survivor err = %v (code=%d)", err, exitCodeForError(err))
	}
	if !strings.Contains(errBuf.String(), "function-renamed): a.go:F:ARITHMETIC_BASE#1 may correspond to a.go:OldF:ARITHMETIC_BASE#1 (run with --baseline-update --baseline-force to accept)") ||
		!strings.Contains(errBuf.String(), "ordinal-shift): a.go:F:ARITHMETIC_BASE#3 may correspond to a.go:F:ARITHMETIC_BASE#2 (run with --baseline-update to refresh)") {
		t.Errorf("expected tailored churn hints on stderr, got %q", errBuf.String())
	}

	// 0 new, 0 resolved -> exit 0 and NO ratchet hint.
	out.Reset()
	mr.baselineDiff = &report.BaselineDiff{Path: "b.json", Total: 1, Matched: []mutator.Mutant{surv1}}
	if err := mr.checkThresholds(&report.Report{MutantsLived: 1}); err != nil {
		t.Fatalf("clean check: %v", err)
	}
	if strings.Contains(out.String(), "--baseline-update to ratchet") {
		t.Errorf("unexpected ratchet hint when 0 resolved: %q", out.String())
	}

	// 0 new, 1 resolved -> exit 0 + ratchet hint.
	out.Reset()
	mr.baselineDiff = &report.BaselineDiff{
		Path:     "b.json",
		Total:    2,
		Matched:  []mutator.Mutant{surv1},
		Resolved: []report.BaselineEntry{{ID: "a.go:Old:RETURN_ZERO#1"}},
	}
	if err := mr.checkThresholds(&report.Report{MutantsLived: 1}); err != nil {
		t.Fatalf("check mode baselined pass: %v", err)
	}
	if !strings.Contains(out.String(), "--baseline-update to ratchet") {
		t.Errorf("expected ratchet hint on stdout, got %q", out.String())
	}
}

func TestPipelineCheckBaselineUpdateRefusalsAndForced(t *testing.T) {
	savePipelineRunSeams(t)
	origBaseSave := baselineSaveFunc
	t.Cleanup(func() { baselineSaveFunc = origBaseSave })

	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	surv1 := mutator.Mutant{StableID: "a.go:F:ARITHMETIC_BASE#1", Type: mutator.ArithmeticBase, RelFile: "a.go", Original: "+", Replacement: "-", Status: mutator.StatusLived}
	surv2 := mutator.Mutant{StableID: "a.go:F:BRANCH_IF#1", Type: mutator.BranchIf, RelFile: "a.go", Original: "ok", Replacement: "{ _ = 0 }", Status: mutator.StatusLived}
	surv3 := mutator.Mutant{StableID: "a.go:init~2:ARITHMETIC_BASE#1", Type: mutator.ArithmeticBase, RelFile: "a.go", Original: "*", Replacement: "/", Status: mutator.StatusLived}
	loaded := &report.Baseline{
		SchemaVersion: report.BaselineSchemaVersion,
		GoModule:      "example.com/m",
		Entries: []report.BaselineEntry{
			{ID: "a.go:OldF:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
			{ID: "a.go:init:ARITHMETIC_BASE#1", Original: "*", Replacement: "/"},
			{ID: "a.go:Old:RETURN_ZERO#1", Original: "x", Replacement: "0"},
		},
	}

	saveCalls := 0
	var saved *report.Baseline
	baselineSaveFunc = func(b *report.Baseline, _ string) error {
		saveCalls++
		saved = b
		return nil
	}

	mr := &mutationRun{
		cfg:            config.Config{Baseline: "b.json"},
		opts:           runOptions{baselineUpdate: true},
		goModule:       "example.com/m",
		term:           report.NewTerminal(&out, 0, false, false),
		loadedBaseline: loaded,
		baselineExists: true,
		baselineDiff: &report.BaselineDiff{
			Path:     "b.json",
			Total:    3,
			New:      []mutator.Mutant{surv1, surv3},
			Resolved: []report.BaselineEntry{{ID: "a.go:Old:RETURN_ZERO#1"}},
			ChurnMatches: []report.BaselineChurnMatch{
				{OldID: "a.go:OldF:ARITHMETIC_BASE#1", NewID: surv1.StableID, Reason: "function-renamed"},
				{OldID: "a.go:init:ARITHMETIC_BASE#1", NewID: surv3.StableID, Reason: "repeated-decl-shift"},
			},
		},
	}

	// 1. INFRA ERROR refuses update without saving (exit 1).
	err := mr.checkThresholds(&report.Report{MutantsInfraError: 1, MutantsTotal: 2})
	if err == nil || exitCodeForError(err) != exitCodeRuntimeError || saveCalls != 0 {
		t.Errorf("infra error update: err=%v code=%d saves=%d", err, exitCodeForError(err), saveCalls)
	}

	// 2. Single blocking function-renamed survivor (blockingNew == 1) without
	// --baseline-force refuses update (exit 10, no save).
	errBuf.Reset()
	err = mr.checkThresholds(&report.Report{MutantsLived: 2})
	if err == nil || exitCodeForError(err) != exitCodeEfficacy || saveCalls != 0 {
		t.Errorf("refused update: err=%v code=%d saves=%d", err, exitCodeForError(err), saveCalls)
	}
	if !strings.Contains(errBuf.String(), "--baseline-update --baseline-force to accept") ||
		strings.Contains(errBuf.String(), "--baseline-update to refresh") {
		t.Errorf("unexpected churn hints in non-forced update stderr: %q", errBuf.String())
	}

	// 3. Forced update with blockingNew == 1 (function-renamed) saves, prints
	// "(forced)" with +0 added, and omits redundant force hint on stderr.
	out.Reset()
	errBuf.Reset()
	mr.opts.baselineForce = true
	if err := mr.checkThresholds(&report.Report{MutantsLived: 2}); err != nil {
		t.Fatalf("forced rename update: %v", err)
	}
	wantRenameLine := "Baseline updated (forced): b.json (2 survivors, +0 added, -1 resolved, 2 IDs refreshed)"
	if saveCalls != 1 || len(saved.Entries) != 2 || !strings.Contains(out.String(), wantRenameLine) {
		t.Errorf("forced rename update: calls=%d len=%d out=%q, want %q", saveCalls, len(saved.Entries), out.String(), wantRenameLine)
	}
	if strings.Contains(errBuf.String(), "--baseline-force to accept") {
		t.Errorf("forced update stderr should not repeat --baseline-force hint: %q", errBuf.String())
	}

	// 4. Forced update with an additional genuinely new survivor reports +1 added.
	out.Reset()
	mr.baselineDiff.New = append(mr.baselineDiff.New, surv2)
	if err := mr.checkThresholds(&report.Report{MutantsLived: 3}); err != nil {
		t.Fatalf("forced new update: %v", err)
	}
	wantNewLine := "Baseline updated (forced): b.json (3 survivors, +1 added, -1 resolved, 2 IDs refreshed)"
	if saveCalls != 2 || len(saved.Entries) != 3 || !strings.Contains(out.String(), wantNewLine) {
		t.Errorf("forced new update: calls=%d len=%d out=%q, want %q", saveCalls, len(saved.Entries), out.String(), wantNewLine)
	}
}

func TestPipelineCheckBaselineUpdateRatchetAndUnchanged(t *testing.T) {
	savePipelineRunSeams(t)
	origBaseSave := baselineSaveFunc
	t.Cleanup(func() { baselineSaveFunc = origBaseSave })

	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	surv1 := mutator.Mutant{StableID: "a.go:F:ARITHMETIC_BASE#2", Type: mutator.ArithmeticBase, RelFile: "a.go", Original: "+", Replacement: "-", Status: mutator.StatusLived}

	saveCalls := 0
	baselineSaveFunc = func(*report.Baseline, string) error {
		saveCalls++
		return nil
	}

	mr := &mutationRun{
		cfg:            config.Config{Baseline: "b.json"},
		opts:           runOptions{baselineUpdate: true},
		goModule:       "example.com/m",
		term:           report.NewTerminal(&out, 0, false, false),
		baselineExists: true,
		loadedBaseline: &report.Baseline{
			SchemaVersion: report.BaselineSchemaVersion,
			GoModule:      "example.com/m",
			Entries: []report.BaselineEntry{
				{ID: "a.go:F:ARITHMETIC_BASE#1", Original: "+", Replacement: "-"},
				{ID: "a.go:Old:RETURN_ZERO#1", Original: "x", Replacement: "0"},
			},
		},
		baselineDiff: &report.BaselineDiff{
			Path:         "b.json",
			Total:        2,
			New:          []mutator.Mutant{surv1},
			Resolved:     []report.BaselineEntry{{ID: "a.go:Old:RETURN_ZERO#1"}},
			ChurnMatches: []report.BaselineChurnMatch{{OldID: "a.go:F:ARITHMETIC_BASE#1", NewID: surv1.StableID, Reason: "ordinal-shift"}},
		},
	}

	// Ratchet / auto-refreshable churn with 0 blocking new survivors (both with and
	// without --baseline-force) saves and prints plain "Baseline updated:".
	for _, force := range []bool{true, false} {
		out.Reset()
		mr.opts.baselineForce = force
		if err := mr.checkThresholds(&report.Report{MutantsLived: 1}); err != nil {
			t.Fatalf("ratchet (force=%v): %v", force, err)
		}
		if !strings.Contains(out.String(), "Baseline updated: b.json (1 survivors, -1 resolved, 1 IDs refreshed)") {
			t.Errorf("ratchet (force=%v): expected plain Baseline updated line, got %q", force, out.String())
		}
	}

	// Unchanged baseline skips saving.
	out.Reset()
	prevSaves := saveCalls
	mr.loadedBaseline = &report.Baseline{
		SchemaVersion: report.BaselineSchemaVersion,
		GoModule:      "example.com/m",
		Entries:       []report.BaselineEntry{{ID: surv1.StableID, Original: "+", Replacement: "-"}},
	}
	mr.baselineDiff = &report.BaselineDiff{Path: "b.json", Total: 1, Matched: []mutator.Mutant{surv1}}
	if err := mr.checkThresholds(&report.Report{MutantsLived: 1}); err != nil {
		t.Fatalf("unchanged update: %v", err)
	}
	if saveCalls != prevSaves || !strings.Contains(out.String(), "Baseline unchanged") {
		t.Errorf("unchanged update: saves=%d (want %d) out=%q", saveCalls, prevSaves, out.String())
	}
}

func TestPipelineCheckBaselineUpdateBootstrapAndErrors(t *testing.T) {
	savePipelineRunSeams(t)
	origBaseSave := baselineSaveFunc
	t.Cleanup(func() { baselineSaveFunc = origBaseSave })

	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	surv1 := mutator.Mutant{StableID: "a.go:F:ARITHMETIC_BASE#1", Type: mutator.ArithmeticBase, RelFile: "a.go", Original: "+", Replacement: "-", Status: mutator.StatusLived}
	surv2 := mutator.Mutant{StableID: "a.go:F:BRANCH_IF#1", Type: mutator.BranchIf, RelFile: "a.go", Original: "ok", Replacement: "true", Status: mutator.StatusLived}

	saveCalls := 0
	var saved *report.Baseline
	baselineSaveFunc = func(b *report.Baseline, _ string) error {
		saveCalls++
		saved = b
		return nil
	}

	mr := &mutationRun{
		cfg:          config.Config{Baseline: "b.json"},
		opts:         runOptions{baselineUpdate: true},
		goModule:     "example.com/m",
		term:         report.NewTerminal(&out, 0, false, false),
		baselineDiff: &report.BaselineDiff{Path: "b.json", New: []mutator.Mutant{surv1, surv2}},
	}

	// Bootstrap with new survivors writes all of them without requiring --baseline-force.
	if err := mr.checkThresholds(&report.Report{MutantsLived: 2}); err != nil {
		t.Fatalf("bootstrap with survivors: %v", err)
	}
	if saveCalls != 1 || len(saved.Entries) != 2 || !strings.Contains(out.String(), "Baseline created") {
		t.Errorf("bootstrap with survivors: saves=%d len=%d out=%q", saveCalls, len(saved.Entries), out.String())
	}

	// Bootstrap with 0 survivors and empty goModule still creates the file.
	out.Reset()
	mr.goModule = ""
	mr.baselineDiff = &report.BaselineDiff{Path: "b.json"}
	if err := mr.checkThresholds(&report.Report{}); err != nil {
		t.Fatalf("bootstrap empty baseline: %v", err)
	}
	if saveCalls != 2 || len(saved.Entries) != 0 || !strings.Contains(out.String(), "Baseline created") {
		t.Errorf("bootstrap empty baseline: saves=%d len=%d out=%q", saveCalls, len(saved.Entries), out.String())
	}

	// Save error wraps underlying error (%w).
	diskErr := errors.New("disk full")
	baselineSaveFunc = func(*report.Baseline, string) error { return diskErr }
	err := mr.checkThresholds(&report.Report{})
	if !errors.Is(err, diskErr) || exitCodeForError(err) != exitCodeRuntimeError {
		t.Errorf("save failure err = %v (code=%d), want wrapped diskErr", err, exitCodeForError(err))
	}
}

func TestPipelineShardingScopePruningAndEmptyShard(t *testing.T) {
	savePipelineSetupSeams(t)
	origCov, origBase, origGitRoot := runCoverageFunc, measureBaselineFunc, gitRootFunc
	t.Cleanup(func() {
		runCoverageFunc, measureBaselineFunc, gitRootFunc = origCov, origBase, origGitRoot
	})

	dir, pkgs, onlyArith := setupShardingTestPackages(t)
	pkgADir, pkgBDir := pkgs[0].Dir, pkgs[1].Dir

	var out, errBuf bytes.Buffer
	stdout, stderr = &out, &errBuf

	// Inactive shard selectShardScope is a no-op; coverageScopePkgs returns full pkgs.
	mrInactive := &mutationRun{pkgs: pkgs}
	if err := mrInactive.selectShardScope(context.Background()); err != nil {
		t.Fatalf("inactive selectShardScope: %v", err)
	}
	if len(mrInactive.coverageScopePkgs()) != 2 {
		t.Fatalf("inactive coverageScopePkgs = %d, want 2", len(mrInactive.coverageScopePkgs()))
	}

	// Shard 1/2 should own only pkg a and prune coveragePatterns to example.com/m/a.
	mr := &mutationRun{
		cfg:             config.Config{Only: []string{"ARITHMETIC_BASE"}, Output: filepath.Join(dir, "shard-1.json")},
		opts:            runOptions{packages: []string{"./..."}, shard: discover.ShardSpec{Index: 1, Total: 2}},
		projectDir:      dir,
		goModule:        "example.com/m",
		term:            report.NewTerminal(&out, 0, false, false),
		enabledMutators: onlyArith,
		pkgs:            pkgs,
		allPkgDirs:      []string{pkgADir, pkgBDir},
		excludedFiles:   []string{"gen.go"},
		coverStart:      time.Now(),
	}
	if err := mr.selectShardScope(context.Background()); err != nil {
		t.Fatalf("selectShardScope: %v", err)
	}
	if mr.shardEmpty || len(mr.shardPkgs) != 1 || mr.shardPkgs[0].ImportPath != "example.com/m/a" {
		t.Fatalf("shard 1/2 shardPkgs = %+v (empty=%v), want [example.com/m/a]", mr.shardPkgs, mr.shardEmpty)
	}
	if got := mr.coverageScopePkgs(); len(got) != 1 || got[0].ImportPath != "example.com/m/a" {
		t.Fatalf("sharded coverageScopePkgs = %+v, want [example.com/m/a]", got)
	}
	mr.resolveCoverageScope(context.Background())
	if !slices.Equal(mr.coveragePatterns, []string{"example.com/m/a"}) || !slices.Equal(mr.rDirs, []string{pkgADir}) {
		t.Fatalf("pruned coverage scope = patterns:%v rDirs:%v, want [example.com/m/a] [%s]", mr.coveragePatterns, mr.rDirs, pkgADir)
	}

	assertShardCoverageOverrides(t, mr, pkgADir)

	// discoverMutants slices to shard 1/2 and writeReports stamps Shard + ShardScope.
	mr.profile = &coverage.Profile{}
	if _, err := mr.discoverMutants(context.Background()); err != nil {
		t.Fatalf("discoverMutants: %v", err)
	}
	if len(mr.mutants) != 1 || mr.mutants[0].Pkg != "example.com/m/a" {
		t.Fatalf("shard 1/2 mutants = %+v", mr.mutants)
	}
	rep, err := mr.writeReports()
	if err != nil {
		t.Fatalf("writeReports: %v", err)
	}
	assertShardReportMetadata(t, rep)

	assertEmptyShardPipeline(t, dir, pkgs, onlyArith, &out)

	// selectShardScope propagates git-diff errors when --changed-since fails.
	gitRootFunc = func(context.Context, string) (string, error) { return "", errors.New("no git") }
	mrErr := &mutationRun{
		cfg:             config.Config{ChangedSince: "main"},
		opts:            runOptions{shard: discover.ShardSpec{Index: 1, Total: 2}},
		projectDir:      dir,
		enabledMutators: onlyArith,
		pkgs:            pkgs,
	}
	if err := mrErr.selectShardScope(context.Background()); err == nil {
		t.Fatal("expected selectShardScope to propagate --changed-since error")
	}
}

func setupShardingTestPackages(t *testing.T) (string, []discover.Package, []mutator.Mutator) {
	t.Helper()
	dir := t.TempDir()
	pkgADir := filepath.Join(dir, "a")
	pkgBDir := filepath.Join(dir, "b")
	if err := os.MkdirAll(pkgADir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pkgBDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgADir, "a.go"), []byte("package a\nfunc F(x int) int { return x + 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgBDir, "b.go"), []byte("package b\nfunc G(x int) int { return x - 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pkgs := []discover.Package{
		{Dir: pkgADir, ImportPath: "example.com/m/a", GoFiles: []string{"a.go"}},
		{Dir: pkgBDir, ImportPath: "example.com/m/b", GoFiles: []string{"b.go"}},
	}
	reg := mutator.NewRegistry()
	return dir, pkgs, reg.EnabledMutators([]string{"ARITHMETIC_BASE"}, nil)
}

func assertShardCoverageOverrides(t *testing.T, mr *mutationRun, pkgADir string) {
	t.Helper()
	// Integration mode with shard narrows integrationClosureFunc to shardPkgs.
	var closureTargets []string
	integrationClosureFunc = func(ctx context.Context, _ string, targets []string, _, _ string) ([]string, []string, string, error) {
		if ctx == nil {
			t.Error("integrationClosureFunc received nil context")
		}
		closureTargets = slices.Clone(targets)
		return []string{"example.com/m/app"}, []string{pkgADir, "/app"}, strings.Join(targets, ","), nil
	}
	mr.cfg.Integration = true
	mr.resolveCoverageScope(t.Context())
	if !slices.Equal(closureTargets, []string{"example.com/m/a"}) {
		t.Fatalf("integration closure targets = %v, want [example.com/m/a]", closureTargets)
	}
	if !slices.Equal(mr.coveragePatterns, []string{"example.com/m/app"}) || !slices.Equal(mr.rDirs, []string{pkgADir, "/app"}) || mr.coverPkgEff != "example.com/m/a" {
		t.Fatalf("integration scope = (%v, %v, %q)", mr.coveragePatterns, mr.rDirs, mr.coverPkgEff)
	}
	mr.cfg.Integration = false

	// Explicit --coverpkg keeps full coveragePatterns and coverageScopePkgs untouched.
	mr.cfg.CoverPkg = "./..."
	if got := mr.coverageScopePkgs(); len(got) != 2 {
		t.Fatalf("coverpkg coverageScopePkgs = %d, want 2", len(got))
	}
	mr.resolveCoverageScope(t.Context())
	if !slices.Equal(mr.coveragePatterns, []string{"./..."}) {
		t.Fatalf("coverpkg coveragePatterns = %v, want [./...]", mr.coveragePatterns)
	}
	mr.cfg.CoverPkg = ""
}

func assertShardReportMetadata(t *testing.T, rep *report.Report) {
	t.Helper()
	if rep.Shard == nil || rep.Shard.Index != 1 || rep.Shard.Total != 2 {
		t.Fatalf("rep.Shard = %+v", rep.Shard)
	}
	if rep.ShardScope == nil || !slices.Equal(rep.ShardScope.InScopeFiles, []string{"a/a.go", "b/b.go"}) ||
		!slices.Equal(rep.ShardScope.ExcludedFiles, []string{"gen.go"}) ||
		!slices.Equal(rep.ShardScope.EnabledTypes, []string{"ARITHMETIC_BASE"}) {
		t.Fatalf("rep.ShardScope = %+v", rep.ShardScope)
	}
}

func assertEmptyShardPipeline(t *testing.T, dir string, pkgs []discover.Package, onlyArith []mutator.Mutator, out *bytes.Buffer) {
	t.Helper()
	// Empty shard (3/3 over 2 mutants): skips coverage, baseline, and resolveCacheDeps.
	mrEmpty := &mutationRun{
		cfg:             config.Config{Cache: filepath.Join(dir, "empty-cache.json"), CoverPkg: "./..."},
		opts:            runOptions{packages: []string{"./..."}, shard: discover.ShardSpec{Index: 3, Total: 3}},
		projectDir:      dir,
		goModule:        "example.com/m",
		term:            report.NewTerminal(out, 0, false, false),
		enabledMutators: onlyArith,
		pkgs:            pkgs,
		allPkgDirs:      []string{pkgs[0].Dir, pkgs[1].Dir},
		loadedCache:     &cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m"},
		coverStart:      time.Now(),
	}
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		t.Fatal("collectCoverage should be skipped for empty shard")
		return "", nil
	}
	measureBaselineFunc = func(context.Context, string, []string, string, []string) (time.Duration, error) {
		t.Fatal("measureBaseline should be skipped for empty shard")
		return 0, nil
	}
	resolveDepsFunc = func(context.Context, string, string, []string, string) (*discover.PackageDeps, error) {
		t.Fatal("resolveCacheDeps should be skipped for empty shard")
		return nil, nil
	}
	if err := mrEmpty.selectShardScope(t.Context()); err != nil {
		t.Fatalf("empty selectShardScope: %v", err)
	}
	if !mrEmpty.shardEmpty {
		t.Fatal("expected shardEmpty=true for shard 3/3 over 2 mutants")
	}
	mrEmpty.resolveCoverageScope(t.Context())
	if len(mrEmpty.coveragePatterns) != 0 || len(mrEmpty.rDirs) != 0 || mrEmpty.coverPkgEff != "" {
		t.Fatalf("empty shard coverage scope not cleared: patterns=%v rDirs=%v coverPkgEff=%q",
			mrEmpty.coveragePatterns, mrEmpty.rDirs, mrEmpty.coverPkgEff)
	}
	mrEmpty.resolveCacheDeps(t.Context())
	out.Reset()
	if err := mrEmpty.collectCoverage(t.Context()); err != nil {
		t.Fatalf("empty collectCoverage: %v", err)
	}
	if !strings.Contains(out.String(), "skipped (empty shard)") {
		t.Errorf("empty collectCoverage missing skip message: %q", out.String())
	}
	out.Reset()
	if err := mrEmpty.measureBaseline(t.Context()); err != nil {
		t.Fatalf("empty measureBaseline: %v", err)
	}
	if !strings.Contains(out.String(), "skipped (empty shard)") {
		t.Errorf("empty measureBaseline missing skip message: %q", out.String())
	}
	if _, err := mrEmpty.discoverMutants(t.Context()); err != nil {
		t.Fatalf("empty discoverMutants: %v", err)
	}
	// Checkpoint on empty shard saves cache without panicking when hasher is nil.
	mrEmpty.checkpoint(true)
	if _, err := os.Stat(mrEmpty.cfg.Cache); err != nil {
		t.Fatalf("empty shard cache not written: %v", err)
	}
}

func TestPipelineResolvePackagesSortsExcludedFiles(t *testing.T) {
	savePipelineSetupSeams(t)

	dir := t.TempDir()
	var out bytes.Buffer
	ex, err := discover.NewExcluder([]string{`skip\.go$`})
	if err != nil {
		t.Fatal(err)
	}
	resolvePackagesFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return []discover.Package{{ImportPath: "example.com/m", Dir: dir, GoFiles: []string{"keep.go", "z_skip.go", "a_skip.go"}}}, nil
	}
	mr := &mutationRun{
		projectDir: dir,
		term:       report.NewTerminal(&out, 0, false, false),
		filters:    runFilters{excluder: ex},
	}
	if err := mr.resolvePackages(t.Context()); err != nil {
		t.Fatalf("resolvePackages: %v", err)
	}
	if !slices.Equal(mr.excludedFiles, []string{"a_skip.go", "z_skip.go"}) {
		t.Errorf("excludedFiles = %v, want [a_skip.go z_skip.go]", mr.excludedFiles)
	}
}

func TestPipelineSelectShardScopeInactiveAndContext(t *testing.T) {
	origErr, origGitRoot := stderr, gitRootFunc
	t.Cleanup(func() { stderr, gitRootFunc = origErr, origGitRoot })

	dir, pkgs, onlyArith := setupShardingTestPackages(t)

	// Inactive shard returns early without setting shardPkgs or shardEmpty.
	mrInactive := &mutationRun{
		projectDir:      dir,
		enabledMutators: onlyArith,
		pkgs:            pkgs,
	}
	if err := mrInactive.selectShardScope(t.Context()); err != nil {
		t.Fatalf("inactive selectShardScope: %v", err)
	}
	if mrInactive.shardEmpty || mrInactive.shardPkgs != nil {
		t.Errorf("inactive selectShardScope mutated state: empty=%v pkgs=%+v", mrInactive.shardEmpty, mrInactive.shardPkgs)
	}

	// Active shard forwards a non-nil context into filterBySource/gitRootFunc.
	var errBuf bytes.Buffer
	stderr = &errBuf
	boom := errors.New("git boom")
	gitRootFunc = func(ctx context.Context, _ string) (string, error) {
		if ctx == nil {
			t.Error("selectShardScope passed nil context to gitRootFunc")
		}
		return "", boom
	}
	mrActive := &mutationRun{
		cfg:             config.Config{ChangedSince: "main"},
		opts:            runOptions{shard: discover.ShardSpec{Index: 1, Total: 2}},
		projectDir:      dir,
		enabledMutators: onlyArith,
		pkgs:            pkgs,
	}
	if err := mrActive.selectShardScope(t.Context()); !errors.Is(err, boom) {
		t.Errorf("active selectShardScope err = %v, want %v", err, boom)
	}
}

func TestPipelineShardedDiscoverSummaryAndSuppressions(t *testing.T) {
	origErr := stderr
	t.Cleanup(func() { stderr = origErr })

	dir := t.TempDir()
	src := `package m

import "fmt"

func F(a int) int {
	// gomutants:disable-next-line ARITHMETIC_BASE
	_ = a + 1
	// gomutants:disable-next-line ARITHMETIC_BASE
	_ = a + 2
	fmt.Println(a + 3)
	fmt.Println(a + 4)
	_ = a + 5
	return a + 6
}
`
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	callEx, err := discover.NewCallExcluder([]string{"fmt.Println"})
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	stderr = &errBuf
	mr := &mutationRun{
		cfg:             config.Config{Only: []string{"ARITHMETIC_BASE"}},
		opts:            runOptions{shard: discover.ShardSpec{Index: 1, Total: 2}},
		projectDir:      dir,
		term:            report.NewTerminal(&out, 0, false, false),
		enabledMutators: mutator.NewRegistry().EnabledMutators([]string{"ARITHMETIC_BASE"}, nil),
		filters:         runFilters{callExcluder: callEx},
		pkgs:            []discover.Package{{ImportPath: "example.com/m", Dir: dir, GoFiles: []string{"a.go"}}},
		profile:         &coverage.Profile{},
	}
	if _, err := mr.discoverMutants(t.Context()); err != nil {
		t.Fatalf("discoverMutants: %v", err)
	}
	if mr.totalDiscovered != 2 || len(mr.mutants) != 1 {
		t.Errorf("totalDiscovered=%d len(mutants)=%d, want 2 and 1", mr.totalDiscovered, len(mr.mutants))
	}
	if len(mr.callSuppressed) != 1 || len(mr.suppressed) != 2 {
		t.Errorf("callSuppressed=%d suppressed=%d, want 1 and 2", len(mr.callSuppressed), len(mr.suppressed))
	}
	wantSummary := "1 found in shard 1/2 of 2 (1 not covered, 0 to test)"
	if !strings.Contains(out.String(), wantSummary) {
		t.Errorf("discoverMutants output = %q, want %q", out.String(), wantSummary)
	}
}

func TestPipelineEvaluateBaselineShardPartialScope(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.go")
	if err := os.WriteFile(aPath, []byte("package m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mr := &mutationRun{
		projectDir: dir,
		goModule:   "example.com/m",
		cfg:        config.Config{Baseline: "b.json"},
		opts:       runOptions{shard: discover.ShardSpec{Index: 1, Total: 2}},
		pkgs:       []discover.Package{{Dir: dir, GoFiles: []string{"a.go"}}},
		loadedBaseline: &report.Baseline{
			SchemaVersion: report.BaselineSchemaVersion,
			GoModule:      "example.com/m",
			Entries: []report.BaselineEntry{
				{ID: "a.go:Keep:BRANCH_IF#1"},
				{ID: "a.go:Killed:BRANCH_IF#1"},
			},
		},
		mutants: []mutator.Mutant{
			{StableID: "a.go:Killed:BRANCH_IF#1", File: aPath, Status: mutator.StatusKilled},
		},
	}
	mr.evaluateBaseline()
	assertBaselineEntryIDs(t, "Shard Preserved", mr.baselineDiff.Preserved, []string{"a.go:Keep:BRANCH_IF#1"})
	assertBaselineEntryIDs(t, "Shard Resolved", mr.baselineDiff.Resolved, []string{"a.go:Killed:BRANCH_IF#1"})
}

func TestPipelineShardScopeReport(t *testing.T) {
	dir := t.TempDir()
	wantFiles := []string{
		"f01.go", "f02.go", "f03.go", "f04.go", "f05.go", "f06.go",
		"f07.go", "f08.go", "f09.go", "f10.go", "f11.go", "f12.go",
	}
	enabled := mutator.NewRegistry().EnabledMutators(nil, []string{"ARITHMETIC_BASE"})
	mr := &mutationRun{
		projectDir:      dir,
		cfg:             config.Config{Disable: []string{"ARITHMETIC_BASE"}},
		enabledMutators: enabled,
		pkgs:            []discover.Package{{Dir: dir, GoFiles: slices.Clone(wantFiles)}},
		excludedFiles:   []string{"gen.go"},
	}

	scope := mr.shardScopeReport()
	if !slices.Equal(scope.InScopeFiles, wantFiles) {
		t.Errorf("InScopeFiles = %v, want sorted %v", scope.InScopeFiles, wantFiles)
	}
	if len(scope.EnabledTypes) != len(enabled) || !slices.IsSorted(scope.EnabledTypes) {
		t.Errorf("EnabledTypes len=%d sorted=%v, want len=%d sorted=true",
			len(scope.EnabledTypes), slices.IsSorted(scope.EnabledTypes), len(enabled))
	}
	if scope.PartialScope {
		t.Error("PartialScope = true with empty ChangedSince, want false")
	}

	mr.cfg.ChangedSince = "main"
	if !mr.shardScopeReport().PartialScope {
		t.Error("PartialScope = false with ChangedSince=main, want true")
	}
}

func TestPipelineWriteReportsShardSuppressedIDs(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	mr := &mutationRun{
		cfg:        config.Config{Output: filepath.Join(dir, "r.json")},
		opts:       runOptions{shard: discover.ShardSpec{Index: 1, Total: 2}},
		projectDir: dir,
		goModule:   "example.com/m",
		coverStart: time.Now(),
		term:       report.NewTerminal(&out, 0, false, false),
	}

	// Zero suppressed mutants leaves SuppressedIDs nil (not empty slice).
	rep, err := mr.writeReports()
	if err != nil {
		t.Fatalf("writeReports (0 suppressed): %v", err)
	}
	if rep.SuppressedIDs != nil {
		t.Errorf("0 suppressed: SuppressedIDs = %#v, want nil", rep.SuppressedIDs)
	}

	// Single suppressed mutant populates SuppressedIDs.
	mr.suppressed = []discover.Suppression{
		{Mutant: mutator.Mutant{StableID: "a.go:F:ARITHMETIC_BASE#1"}, Reason: "directive"},
	}
	rep, err = mr.writeReports()
	if err != nil {
		t.Fatalf("writeReports (1 suppressed): %v", err)
	}
	if !slices.Equal(rep.SuppressedIDs, []string{"a.go:F:ARITHMETIC_BASE#1"}) {
		t.Errorf("1 suppressed: SuppressedIDs = %v, want [a.go:F:ARITHMETIC_BASE#1]", rep.SuppressedIDs)
	}
}
