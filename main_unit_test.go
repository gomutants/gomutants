package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/discover"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/report"
)

func TestExitCodeConstants(t *testing.T) {
	if exitCodeRuntimeError != 1 || exitCodeUsageError != 2 ||
		exitCodeEfficacy != 10 || exitCodeMutantCoverage != 11 {
		t.Errorf("exit codes = (%d, %d, %d, %d), want (1, 2, 10, 11)",
			exitCodeRuntimeError, exitCodeUsageError, exitCodeEfficacy, exitCodeMutantCoverage)
	}
}

func restoreBuildMeta(t *testing.T) {
	t.Helper()
	origRead := readBuildInfoFunc
	origVer, origCommit, origDate := version, commit, buildDate
	t.Cleanup(func() {
		readBuildInfoFunc = origRead
		version, commit, buildDate = origVer, origCommit, origDate
	})
}

func TestReadBuildMetaNoBuildInfo(t *testing.T) {
	restoreBuildMeta(t)
	version, commit, buildDate = devVersion, devCommit, devBuildDate
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) { return nil, false }
	m := readBuildMeta()
	if m.version != devVersion || m.commit != devCommit || m.buildDate != devBuildDate {
		t.Errorf("readBuildMeta() = %+v", m)
	}
	if got := effectiveVersion(); got != devVersion {
		t.Errorf("effectiveVersion() = %q, want %q", got, devVersion)
	}
	if got := cacheToolVersion(); got != "dev+nobuildinfo" {
		t.Errorf("cacheToolVersion() = %q, want dev+nobuildinfo", got)
	}
}

func TestReadBuildMetaModuleVersion(t *testing.T) {
	restoreBuildMeta(t)
	version, commit, buildDate = devVersion, devCommit, devBuildDate
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Main: debug.Module{Version: "v1.2.3"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "0123456789abcdef"},
				{Key: "vcs.time", Value: "2026-01-01T00:00:00Z"},
				{Key: "vcs.modified", Value: "true"},
			},
		}, true
	}
	m := readBuildMeta()
	if m.version != "1.2.3" || m.commit != "0123456789abcdef" || m.buildDate != "2026-01-01T00:00:00Z" || !m.vcsDirty {
		t.Errorf("readBuildMeta() = %+v", m)
	}
	if got := cacheToolVersion(); got != "1.2.3+0123456789ab.dirty" {
		t.Errorf("cacheToolVersion() = %q", got)
	}
}

func TestReadBuildMetaRevisionTruncationAndEmptyFields(t *testing.T) {
	restoreBuildMeta(t)
	version, commit, buildDate = devVersion, devCommit, devBuildDate
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Main: debug.Module{Version: "(devel)"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "0123456789ab"},
				{Key: "vcs.time", Value: ""},
				{Key: "vcs.modified", Value: "false"},
			},
		}, true
	}
	m := readBuildMeta()
	if m.version != devVersion || m.buildDate != devBuildDate || m.vcsDirty {
		t.Errorf("readBuildMeta() = %+v", m)
	}
	if got := cacheToolVersion(); got != "dev+0123456789ab" {
		t.Errorf("cacheToolVersion() = %q", got)
	}
	// Exact 13-char revision truncates to 12 (kills 12 -> 13).
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abc"}},
		}, true
	}
	if got := cacheToolVersion(); got != "dev+0123456789ab" {
		t.Errorf("13-char rev cacheToolVersion() = %q", got)
	}
	// Empty Main.Version keeps devVersion.
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Version: ""}}, true
	}
	if got := readBuildMeta().version; got != devVersion {
		t.Errorf("empty Main.Version gave %q", got)
	}
	// Empty vcs.revision does not overwrite devCommit.
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: ""}},
		}, true
	}
	if got := readBuildMeta().commit; got != devCommit {
		t.Errorf("empty vcs.revision gave commit %q", got)
	}
}

func TestReadBuildMetaLdflagsWin(t *testing.T) {
	restoreBuildMeta(t)
	version, commit, buildDate = "9.9.9", "deadbeef", "2025-12-31"
	readBuildInfoFunc = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Main: debug.Module{Version: "v1.0.0"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "11111111111111"},
				{Key: "vcs.time", Value: "2026-01-01"},
			},
		}, true
	}
	m := readBuildMeta()
	if m.version != "9.9.9" || m.commit != "deadbeef" || m.buildDate != "2025-12-31" {
		t.Errorf("ldflag override failed: %+v", m)
	}
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

func TestWriteMutatorCatalogErrorsAndFormatting(t *testing.T) {
	boom := errors.New("write failed")
	entries := []mutator.CatalogEntry{
		{Type: "", Description: "", Example: "a < b && c > d"},
		{Type: mutator.ArithmeticBase, Description: "swap", Example: "a + b -> a - b"},
	}
	var buf bytes.Buffer
	if err := writeMutatorCatalog(&buf, entries); err != nil {
		t.Fatalf("writeMutatorCatalog: %v", err)
	}
	// Empty single row has cell widths 0 + padding 2 each = 4 spaces (kills minwidth 0 -> 1).
	var emptyBuf bytes.Buffer
	if err := writeMutatorCatalog(&emptyBuf, []mutator.CatalogEntry{{Example: "x"}}); err != nil {
		t.Fatalf("writeMutatorCatalog empty: %v", err)
	}
	if got := emptyBuf.String(); got != "    x\n" {
		t.Errorf("empty row = %q, want %q", got, "    x\n")
	}

	// Example with <...> must stay intact (kills tabwriter flags 0 -> 1 FilterHTML).
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 2 || lines[0] != "                       a < b && c > d" {
		t.Errorf("unexpected catalog output:\n%s", buf.String())
	}

	// Huge entry overflows tabwriter's internal buffer during Fprintf so
	// Fprintf itself returns the error (not just Flush).
	big := []mutator.CatalogEntry{{Type: mutator.MutationType(strings.Repeat("x", 1024))}}
	if err := writeMutatorCatalog(failingWriter{err: boom}, big); !errors.Is(err, boom) {
		t.Errorf("writeMutatorCatalog error = %v, want %v", err, boom)
	}
}

func TestMainFunctionEntryPoint(t *testing.T) {
	origArgs := os.Args
	origExit := osExitFunc
	origOut, origErr := stdout, stderr
	t.Cleanup(func() {
		os.Args = origArgs
		osExitFunc = origExit
		stdout, stderr = origOut, origErr
	})

	var outBuf, errBuf bytes.Buffer
	stdout, stderr = &outBuf, &errBuf
	exitCode := -1
	osExitFunc = func(code int) { exitCode = code }

	// Success path: --version prints and does not call osExitFunc.
	os.Args = []string{"gomutants", "--version"}
	main()
	if exitCode != -1 {
		t.Errorf("main(--version) exited with %d, want no exit", exitCode)
	}
	if !strings.Contains(outBuf.String(), "gomutants v") {
		t.Errorf("main(--version) stdout = %q", outBuf.String())
	}

	// Error path: invalid combo prints via main's own fmt.Fprintf and calls osExitFunc(2).
	errBuf.Reset()
	os.Args = []string{"gomutants", "--quiet", "--verbose"}
	main()
	if exitCode != exitCodeUsageError {
		t.Errorf("main(bad flag) exitCode = %d, want %d", exitCode, exitCodeUsageError)
	}
	if !strings.Contains(errBuf.String(), "gomutants: --quiet and --verbose") {
		t.Errorf("main(bad flag) stderr = %q", errBuf.String())
	}

	// Signal context must stay live until main() returns (kills DEFER_REMOVE
	// on `defer stop()` in main, since stop() cancels ctx immediately).
	origResolve := resolvePackagesFunc
	t.Cleanup(func() { resolvePackagesFunc = origResolve })
	resolveCalled := false
	resolvePackagesFunc = func(ctx context.Context, _ string, _ []string, _ string) ([]discover.Package, error) {
		resolveCalled = true
		if ctx.Err() != nil {
			t.Errorf("main() passed already-cancelled ctx to run(): %v", ctx.Err())
		}
		return nil, errors.New("stop after ctx check")
	}
	errBuf.Reset()
	exitCode = -1
	os.Args = []string{"gomutants", "--config", filepath.Join(t.TempDir(), "none.yml"), "--cache=off", "."}
	main()
	if !resolveCalled {
		t.Errorf("main() exited before resolvePackagesFunc (stderr=%q)", errBuf.String())
	}
	if exitCode != exitCodeRuntimeError {
		t.Errorf("main(ctx check) exitCode = %d, want %d", exitCode, exitCodeRuntimeError)
	}
}

func TestInfoFlagAndExitError(t *testing.T) {
	origOut := stdout
	t.Cleanup(func() { stdout = origOut })
	var out bytes.Buffer
	stdout = &out

	done, err := runInfoFlag(&cliOptions{showVersion: true})
	if !done || err != nil || !strings.Contains(out.String(), "gomutants v") {
		t.Errorf("showVersion: done=%v err=%v out=%q", done, err, out.String())
	}
	out.Reset()
	done, err = runInfoFlag(&cliOptions{listMutators: true})
	if !done || err != nil || !strings.Contains(out.String(), "ARITHMETIC_BASE") {
		t.Errorf("listMutators: done=%v err=%v out=%q", done, err, out.String())
	}
	// Failing stdout propagates writeMutatorCatalog error.
	boom := errors.New("catalog write fail")
	stdout = failingWriter{err: boom}
	done, err = runInfoFlag(&cliOptions{listMutators: true})
	if !done || !errors.Is(err, boom) {
		t.Errorf("listMutators error: done=%v err=%v, want (true, %v)", done, err, boom)
	}

	ee := &exitError{code: 7, err: errors.New("boom")}
	if ee.Error() != "boom" {
		t.Errorf("exitError.Error() = %q, want boom", ee.Error())
	}
}

func TestGoVersionPaths(t *testing.T) {
	if got := runGoVersion(context.Background()); !strings.HasPrefix(got, "go version") {
		t.Errorf("runGoVersion() = %q, want go version ...", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := runGoVersion(ctx); got != "go-version-unavailable" {
		t.Errorf("runGoVersion(cancelled) = %q, want go-version-unavailable", got)
	}
}

func TestIntegrationScopePaths(t *testing.T) {
	origClosure := integrationClosureFunc
	origResolve := resolvePackagesFunc
	t.Cleanup(func() {
		integrationClosureFunc = origClosure
		resolvePackagesFunc = origResolve
	})

	pkgs := []discover.Package{
		{ImportPath: "m/a", Dir: "/m/a"},
		{ImportPath: "m/b", Dir: "/m/b"},
	}

	t.Run("closure succeeds", func(t *testing.T) {
		testIntegrationScopeClosureSucceeds(t, pkgs)
	})
	t.Run("closure fails, ResolvePackages succeeds", func(t *testing.T) {
		testIntegrationScopeResolveFallback(t, pkgs)
	})
	t.Run("closure and ResolvePackages both fail", func(t *testing.T) {
		testIntegrationScopeBothFail(t, pkgs)
	})
}

func testIntegrationScopeClosureSucceeds(t *testing.T, pkgs []discover.Package) {
	t.Helper()
	var gotTargets []string
	integrationClosureFunc = func(ctx context.Context, _ string, targets []string, _, _ string) ([]string, []string, string, error) {
		if ctx == nil {
			t.Error("integrationClosureFunc received nil context")
		}
		gotTargets = targets
		return []string{"m/a", "m/app"}, []string{"/m/a", "/m/app"}, "m/a,m/b", nil
	}
	var errBuf bytes.Buffer
	pats, dirs, cpkg := integrationScope(context.Background(), "/m", "m", pkgs, "", &errBuf)
	if !slices.Equal(gotTargets, []string{"m/a", "m/b"}) {
		t.Errorf("targets = %v", gotTargets)
	}
	if !slices.Equal(pats, []string{"m/a", "m/app"}) || !slices.Equal(dirs, []string{"/m/a", "/m/app"}) || cpkg != "m/a,m/b" {
		t.Errorf("got (%v, %v, %q)", pats, dirs, cpkg)
	}
	if errBuf.Len() != 0 {
		t.Errorf("unexpected stderr: %q", errBuf.String())
	}
}

func testIntegrationScopeResolveFallback(t *testing.T, pkgs []discover.Package) {
	t.Helper()
	integrationClosureFunc = func(context.Context, string, []string, string, string) ([]string, []string, string, error) {
		return nil, nil, "", errors.New("closure boom")
	}
	resolvePackagesFunc = func(ctx context.Context, _ string, _ []string, _ string) ([]discover.Package, error) {
		if ctx == nil {
			t.Error("resolvePackagesFunc received nil context")
		}
		return []discover.Package{{ImportPath: "m/all", Dir: "/m/all"}}, nil
	}
	var errBuf bytes.Buffer
	pats, dirs, cpkg := integrationScope(context.Background(), "/m", "m", pkgs, "", &errBuf)
	if !strings.Contains(errBuf.String(), "integration closure failed") {
		t.Errorf("missing fallback warning: %q", errBuf.String())
	}
	if !slices.Equal(pats, []string{"./..."}) || !slices.Equal(dirs, []string{"/m/all"}) || cpkg != "m/a,m/b" {
		t.Errorf("got (%v, %v, %q)", pats, dirs, cpkg)
	}
}

func testIntegrationScopeBothFail(t *testing.T, pkgs []discover.Package) {
	t.Helper()
	integrationClosureFunc = func(context.Context, string, []string, string, string) ([]string, []string, string, error) {
		return nil, nil, "", errors.New("closure boom")
	}
	resolvePackagesFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return nil, errors.New("resolve boom")
	}
	var errBuf bytes.Buffer
	pats, dirs, cpkg := integrationScope(context.Background(), "/m", "m", pkgs, "", &errBuf)
	if !slices.Equal(pats, []string{"./..."}) || !slices.Equal(dirs, []string{"/m/a", "/m/b"}) || cpkg != "m/a,m/b" {
		t.Errorf("got (%v, %v, %q)", pats, dirs, cpkg)
	}
}

func TestCoveragePkgDirsErrorsAndDedup(t *testing.T) {
	orig := resolveCoverPkgFunc
	t.Cleanup(func() { resolveCoverPkgFunc = orig })

	pkgs := []discover.Package{{Dir: "/m/a"}}

	boom := errors.New("resolve err")
	resolveCoverPkgFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return nil, boom
	}
	if _, err := coveragePkgDirs(context.Background(), "/m", pkgs, "./...", ""); !errors.Is(err, boom) {
		t.Errorf("err = %v, want %v", err, boom)
	}

	resolveCoverPkgFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return []discover.Package{{Dir: "/m/a"}, {Dir: "/m/b"}, {Dir: "/m/b"}}, nil
	}
	dirs, err := coveragePkgDirs(context.Background(), "/m", pkgs, "./...", "")
	if err != nil {
		t.Fatalf("coveragePkgDirs: %v", err)
	}
	if !slices.Equal(dirs, []string{"/m/a", "/m/b"}) {
		t.Errorf("dirs = %v, want [/m/a /m/b]", dirs)
	}
}

func TestReadModuleNameWrapsErrors(t *testing.T) {
	_, err := readModuleName(t.TempDir())
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing go.mod err = %v, want wrapped os.ErrNotExist", err)
	}

	dir := t.TempDir()
	longComment := "// " + strings.Repeat("a", 70*1024) + "\nmodule example.com/m\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(longComment), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = readModuleName(dir)
	if !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("oversized go.mod err = %v, want wrapped bufio.ErrTooLong", err)
	}

	// Bare "module" line (len(fields)==1) must be skipped, not panic on fields[1].
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "go.mod"), []byte("module\nmodule example.com/ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if mod, err := readModuleName(dir2); err != nil || mod != "example.com/ok" {
		t.Errorf("bare module line: got (%q, %v), want (example.com/ok, nil)", mod, err)
	}
}

func TestMainHelpersUnit(t *testing.T) {
	// checkTestFlags: continue (not break) after non-test-prefixed flag past -args.
	if err := checkTestFlags([]string{"-args", "-custom", "-test.run=X"}); err == nil {
		t.Error("expected -test.run after -args -custom to be rejected")
	}
	// isFlagBoundary: --args spelling.
	if err := checkTestFlags([]string{"--args", "-run=custom"}); err != nil {
		t.Errorf("--args should relax unprefixed -run: %v", err)
	}
	// boundaryConsumed: non-flag word before -args does not consume -args.
	if err := checkTestFlags([]string{"plain", "-args", "-run=custom"}); err != nil {
		t.Errorf("non-flag before -args should not consume boundary: %v", err)
	}

	// dirsOfPackages deduplicates.
	if got := dirsOfPackages([]discover.Package{{Dir: "/a"}, {Dir: "/a"}, {Dir: "/b"}}); !slices.Equal(got, []string{"/a", "/b"}) {
		t.Errorf("dirsOfPackages = %v, want [/a /b]", got)
	}

	// embedFilesByDir includes 1-file embeds (kills len > 0 -> > 1).
	em := embedFilesByDir([]discover.Package{{Dir: "/a", EmbedFiles: []string{"x.txt"}}, {Dir: "/b"}})
	if len(em) != 1 || !slices.Equal(em["/a"], []string{"x.txt"}) {
		t.Errorf("embedFilesByDir = %v", em)
	}

	// coverageTestFlags with testCPU=1 (kills testCPU > 0 -> > 1).
	if got := coverageTestFlags([]string{"-v"}, true, 1); !slices.Equal(got, []string{"-cpu=1", "-short", "-v"}) {
		t.Errorf("coverageTestFlags = %v", got)
	}

	// captureCoverageEnv includes configured env vars.
	t.Setenv("GOOS", "plan9")
	t.Setenv("GOARCH", "arm64")
	snap := captureCoverageEnv()
	if !strings.Contains(snap, "GOOS=plan9|") || !strings.Contains(snap, "GOARCH=arm64|") {
		t.Errorf("captureCoverageEnv = %q", snap)
	}
}

func TestMainDroppedAndEmptyCoverPkg(t *testing.T) {
	// coveragePkgDirs with empty coverPkg returns dirs without calling resolveCoverPkgFunc.
	orig := resolveCoverPkgFunc
	t.Cleanup(func() { resolveCoverPkgFunc = orig })
	resolveCoverPkgFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return nil, errors.New("should not be called")
	}
	dirs, err := coveragePkgDirs(context.Background(), "/m", []discover.Package{{Dir: "/m/a"}}, "", "")
	if err != nil || !slices.Equal(dirs, []string{"/m/a"}) {
		t.Errorf("coveragePkgDirs empty coverPkg = (%v, %v)", dirs, err)
	}

	// runMutantDroppedError & suppressionReason.
	sup := []discover.Suppression{{Mutant: mutator.Mutant{RelFile: "a.go", Line: 7}, Reason: "why"}}
	if err := runMutantDroppedError("id1", "main", sup); err == nil || !strings.Contains(err.Error(), "a.go:7 (why)") {
		t.Errorf("suppressed err = %v", err)
	}
	supNoReason := []discover.Suppression{{Mutant: mutator.Mutant{RelFile: "a.go", Line: 7}}}
	if err := runMutantDroppedError("id1", "main", supNoReason); err == nil || !strings.Contains(err.Error(), "a.go:7 (no reason)") {
		t.Errorf("no-reason suppressed err = %v", err)
	}
	if err := runMutantDroppedError("id1", "main", nil); err == nil || !strings.Contains(err.Error(), `changed since "main"`) {
		t.Errorf("changed-since err = %v", err)
	}
}

type runOrchestrationHarness struct {
	t       *testing.T
	dir     string
	srcPath string
	covFile string
	outBuf  bytes.Buffer
	errBuf  bytes.Buffer
}

func newRunOrchestrationHarness(t *testing.T) *runOrchestrationHarness {
	t.Helper()
	origOut, origErr := stdout, stderr
	origGetwd := getwdFunc
	origGoRoot := goRootFunc
	origResolve := resolvePackagesFunc
	origMkdir := mkdirTempFunc
	origCov := runCoverageFunc
	origBase := measureBaselineFunc
	origParse := parseBytesFunc
	origPreRead := preReadFilesFunc
	origMap := buildTestMapFunc
	origLoad := cacheLoadFunc
	origSave := cacheSaveFunc
	origGoVer := goVersionFunc
	origDeps := resolveDepsFunc
	t.Cleanup(func() {
		stdout, stderr = origOut, origErr
		getwdFunc = origGetwd
		goRootFunc = origGoRoot
		resolvePackagesFunc = origResolve
		mkdirTempFunc = origMkdir
		runCoverageFunc = origCov
		measureBaselineFunc = origBase
		parseBytesFunc = origParse
		preReadFilesFunc = origPreRead
		buildTestMapFunc = origMap
		cacheLoadFunc = origLoad
		cacheSaveFunc = origSave
		goVersionFunc = origGoVer
		resolveDepsFunc = origDeps
	})

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "a.go")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcPath, []byte("package m\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	covFile := filepath.Join(dir, "cov.out")
	if err := os.WriteFile(covFile, []byte("mode: set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &runOrchestrationHarness{t: t, dir: dir, srcPath: srcPath, covFile: covFile}
	h.reset()
	return h
}

func (h *runOrchestrationHarness) reset() {
	h.outBuf.Reset()
	h.errBuf.Reset()
	stdout, stderr = &h.outBuf, &h.errBuf
	getwdFunc = func() (string, error) { return h.dir, nil }
	goRootFunc = func(context.Context, string) (string, error) { return "/goroot", nil }
	resolvePackagesFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return []discover.Package{{ImportPath: "example.com/m", Dir: h.dir, GoFiles: []string{"a.go"}}}, nil
	}
	mkdirTempFunc = func(string, string) (string, error) { return h.t.TempDir(), nil }
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return h.covFile, nil
	}
	measureBaselineFunc = func(context.Context, string, []string, string, []string) (time.Duration, error) {
		return 10 * time.Millisecond, nil
	}
	parseBytesFunc = coverage.ParseBytes
	preReadFilesFunc = discover.PreReadFiles
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return &coverage.TestMap{}, nil
	}
	cacheLoadFunc = func(string, string, string, string, string, string) *cache.Cache {
		return &cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m"}
	}
	cacheSaveFunc = func(*cache.Cache, string) error { return nil }
	goVersionFunc = func(context.Context) string { return "go1.26" }
	resolveDepsFunc = func(context.Context, string, string, []string, string) (*discover.PackageDeps, error) {
		return &discover.PackageDeps{}, nil
	}
}

func (h *runOrchestrationHarness) baseArgs(extra ...string) []string {
	return append([]string{
		"--config", filepath.Join(h.dir, "none.yml"),
		"--cache=off",
		"-o", filepath.Join(h.dir, "report.json"),
	}, extra...)
}

// TestMainRunOrchestrationEarlyErrors exercises early phase errors in run()
// using in-process seams so no real `go test` subprocesses run.
func TestMainRunOrchestrationEarlyErrors(t *testing.T) {
	h := newRunOrchestrationHarness(t)
	boom := errors.New("boom")

	// runInfoFlag error propagation (--list-mutators with failing stdout)
	h.reset()
	stdout = failingWriter{err: boom}
	if err := run(context.Background(), []string{"--list-mutators"}); !errors.Is(err, boom) {
		t.Errorf("run(--list-mutators) err = %v, want %v", err, boom)
	}

	// loadConfig error
	h.reset()
	if err := run(context.Background(), h.baseArgs("--memory-cap=1MiB")); err == nil {
		t.Error("expected loadConfig error")
	}

	// setup error (getwd fails)
	h.reset()
	getwdFunc = func() (string, error) { return "", boom }
	if err := run(context.Background(), h.baseArgs()); !errors.Is(err, boom) {
		t.Errorf("setup err = %v, want %v", err, boom)
	}

	// resolvePackages error
	h.reset()
	resolvePackagesFunc = func(context.Context, string, []string, string) ([]discover.Package, error) {
		return nil, boom
	}
	if err := run(context.Background(), h.baseArgs()); !errors.Is(err, boom) {
		t.Errorf("resolvePackages err = %v, want %v", err, boom)
	}

	// checkRunMutantID error must fail fast (before coverage) with usage exit code.
	h.reset()
	covCalled := false
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		covCalled = true
		return h.covFile, nil
	}
	if err := run(context.Background(), h.baseArgs("--run-mutant-id=nope")); err == nil || exitCodeForError(err) != exitCodeUsageError || covCalled {
		t.Errorf("checkRunMutantID: err=%v code=%d covCalled=%v", err, exitCodeForError(err), covCalled)
	}

	// makeTempDir error
	h.reset()
	mkdirTempFunc = func(string, string) (string, error) { return "", boom }
	if err := run(context.Background(), h.baseArgs()); !errors.Is(err, boom) {
		t.Errorf("makeTempDir err = %v, want %v", err, boom)
	}

	// collectCoverage error
	h.reset()
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return "", boom
	}
	if err := run(context.Background(), h.baseArgs()); !errors.Is(err, boom) {
		t.Errorf("collectCoverage err = %v, want %v", err, boom)
	}

	// measureBaseline error
	h.reset()
	measureBaselineFunc = func(context.Context, string, []string, string, []string) (time.Duration, error) {
		return 0, boom
	}
	if err := run(context.Background(), h.baseArgs()); !errors.Is(err, boom) {
		t.Errorf("measureBaseline err = %v, want %v", err, boom)
	}
}

func TestMainRunOrchestrationDiscoveryAndDryRun(t *testing.T) {
	h := newRunOrchestrationHarness(t)
	boom := errors.New("boom")

	// discoverMutants error (invalid --changed-since)
	h.reset()
	if err := run(context.Background(), h.baseArgs("--changed-since=no-such-ref")); err == nil {
		t.Error("expected discoverMutants error on non-git dir")
	}

	// --dry-run prints mutants and returns nil
	h.reset()
	if err := run(context.Background(), h.baseArgs("--dry-run")); err != nil {
		t.Errorf("dry-run err = %v", err)
	}
	if !strings.Contains(h.outBuf.String(), "a.go:") {
		t.Errorf("dry-run output = %q", h.outBuf.String())
	}

	// preReadSources error
	h.reset()
	preReadFilesFunc = func([]discover.Package, map[string]*discover.ParsedFile) (map[string][]byte, error) {
		return nil, boom
	}
	if err := run(context.Background(), h.baseArgs()); !errors.Is(err, boom) {
		t.Errorf("preReadSources err = %v, want %v", err, boom)
	}

	// buildTestMap error (fatal under --coverpkg)
	h.reset()
	parseBytesFunc = func([]byte) (*coverage.Profile, error) {
		return coverage.ParseBytes([]byte("mode: set\nexample.com/m/a.go:3.24,3.41 1 1\n"))
	}
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return nil, boom
	}
	if err := run(context.Background(), h.baseArgs("--coverpkg=example.com/m")); !errors.Is(err, boom) {
		t.Errorf("buildTestMap err = %v, want %v", err, boom)
	}
}

func TestMainRunOrchestrationCachedAndEndPaths(t *testing.T) {
	h := newRunOrchestrationHarness(t)

	// Happy path with --cache: exercises resolveCoverageScope, resolveCacheDeps,
	// applyCache (pre-seeded cache hit), runMutants (final checkpoint save), and checkThresholds.
	h.reset()
	depsCalled := false
	resolveDepsFunc = func(context.Context, string, string, []string, string) (*discover.PackageDeps, error) {
		depsCalled = true
		return &discover.PackageDeps{}, nil
	}
	// Precompute hashes for a.go's mutants so applyCache actually hits.
	fset := token.NewFileSet()
	discRes := discover.Discover(fset, []discover.Package{{ImportPath: "example.com/m", Dir: h.dir, GoFiles: []string{"a.go"}}}, mutator.NewRegistry().EnabledMutators(nil, nil), h.dir, io.Discard)
	for i := range discRes.Mutants {
		discRes.Mutants[i].Status = mutator.StatusKilled
	}
	seedCache := &cache.Cache{SchemaVersion: cache.SchemaVersion, GoModule: "example.com/m"}
	seedHasher := cache.NewHasher(map[string][]byte{h.srcPath: []byte("package m\n\nfunc Add(a, b int) int { return a + b }\n")}, cache.Deps{})
	seedCache.Update(discRes.Mutants, seedHasher, h.dir)
	parseBytesFunc = func([]byte) (*coverage.Profile, error) {
		return coverage.ParseBytes([]byte("mode: set\nexample.com/m/a.go:3.24,3.41 1 1\n"))
	}
	cacheLoadFunc = func(string, string, string, string, string, string) *cache.Cache {
		return seedCache
	}
	saveCalled := false
	cacheSaveFunc = func(*cache.Cache, string) error {
		saveCalled = true
		return nil
	}
	if err := run(context.Background(), []string{
		"--config", filepath.Join(h.dir, "none.yml"),
		"--cache", filepath.Join(h.dir, "c.json"),
		"-o", filepath.Join(h.dir, "report.json"),
		"--threshold-efficacy=100",
	}); err != nil {
		t.Errorf("cached happy path err = %v", err)
	}
	if !depsCalled || !saveCalled {
		t.Errorf("depsCalled=%v saveCalled=%v, want both true", depsCalled, saveCalled)
	}
	if !strings.Contains(h.outBuf.String(), "Cache:") {
		t.Errorf("expected applyCache hit info in stdout, got %q", h.outBuf.String())
	}

	// Integration run forwards non-nil ctx into resolveCoverageScope (kills CONTEXT_NIL on main.go).
	h.reset()
	origClosure := integrationClosureFunc
	t.Cleanup(func() { integrationClosureFunc = origClosure })
	closureCtxSeen := false
	integrationClosureFunc = func(ctx context.Context, _ string, targets []string, _, _ string) ([]string, []string, string, error) {
		if ctx == nil {
			t.Error("integrationClosureFunc received nil context from run()")
		}
		closureCtxSeen = true
		return targets, []string{h.dir}, strings.Join(targets, ","), nil
	}
	if err := run(context.Background(), h.baseArgs("--integration")); err != nil {
		t.Errorf("integration run err = %v", err)
	}
	if !closureCtxSeen {
		t.Error("expected integrationClosureFunc to be called under --integration")
	}

	// checkThresholds failure path (--threshold-mcover=100 on 0% covered)
	h.reset()
	err := run(context.Background(), h.baseArgs("--threshold-mcover=100"))
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitCodeMutantCoverage {
		t.Errorf("threshold-mcover err = %v, want exitCodeMutantCoverage", err)
	}

	// writeReports error (output path is a directory)
	h.reset()
	if err := run(context.Background(), []string{
		"--config", filepath.Join(h.dir, "none.yml"),
		"--cache=off",
		"-o", h.dir,
	}); err == nil {
		t.Error("expected writeReports error when -o is a directory")
	}

	// Interrupted context during runMutants with a failing worker (non-dir tmpDir)
	// produces INFRA ERROR mutants, returns ctx.Err(), and invokes warnInfraErrors.
	h.reset()
	blocker := filepath.Join(h.dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mkdirTempFunc = func(string, string) (string, error) { return blocker, nil }
	ctx, cancel := context.WithCancel(context.Background())
	parseBytesFunc = func([]byte) (*coverage.Profile, error) {
		return coverage.ParseBytes([]byte("mode: set\nexample.com/m/a.go:3.24,3.41 1 1\n"))
	}
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		cancel()
		return &coverage.TestMap{}, nil
	}
	if err := run(ctx, h.baseArgs()); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted run err = %v, want context.Canceled", err)
	}
	if !strings.Contains(h.errBuf.String(), "ended in INFRA ERROR") {
		t.Errorf("interrupted run with INFRA ERROR should warn on stderr, got %q", h.errBuf.String())
	}
}

func TestRunBaselineAndInterrupt(t *testing.T) {
	h := newRunOrchestrationHarness(t)
	origBaseLoad, origPool := baselineLoadFunc, runPoolFunc
	t.Cleanup(func() { baselineLoadFunc, runPoolFunc = origBaseLoad, origPool })

	reportPath := filepath.Join(h.dir, "report.json")
	setCovered := func() {
		parseBytesFunc = func([]byte) (*coverage.Profile, error) {
			return coverage.ParseBytes([]byte("mode: set\nexample.com/m/a.go:3.24,3.41 1 1\n"))
		}
	}
	setCovered()
	runPoolFunc = func(_ context.Context, _ poolRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) {
		for i := range mutants {
			if mutants[i].Status == mutator.StatusPending {
				mutants[i].Status = mutator.StatusLived
				onResult(mutants[i])
			}
		}
	}

	// 1. Without --baseline: report.Baseline must remain nil.
	if err := run(context.Background(), h.baseArgs()); err != nil {
		t.Fatalf("run without baseline: %v", err)
	}
	if r := loadReport(t, reportPath); r.Baseline != nil {
		t.Errorf("expected nil report.Baseline when --baseline is unset, got %+v", r.Baseline)
	}

	// 2. With --baseline (empty baseline) and LIVED mutant: evaluateBaseline runs,
	// populates report.Baseline, and exits 10.
	h.reset()
	setCovered()
	baselineLoadFunc = func(_, _ string) (*report.Baseline, error) {
		return &report.Baseline{SchemaVersion: report.BaselineSchemaVersion, GoModule: "example.com/m"}, nil
	}
	err := run(context.Background(), h.baseArgs("--baseline", "b.json"))
	if exitCodeForError(err) != exitCodeEfficacy {
		t.Fatalf("baseline new survivor err = %v (code=%d), want exit %d", err, exitCodeForError(err), exitCodeEfficacy)
	}
	if r := loadReport(t, reportPath); r.Baseline == nil || r.Baseline.New == 0 {
		t.Errorf("expected populated report.Baseline with New > 0, got %+v", r.Baseline)
	}

	// 3. With --baseline and interrupted context during runMutants: evaluateBaseline
	// must be skipped so report.Baseline stays nil and ctx.Err() is returned.
	h.reset()
	setCovered()
	ctx, cancel := context.WithCancel(context.Background())
	runPoolFunc = func(_ context.Context, _ poolRunConfig, _ []mutator.Mutant, _ func(mutator.Mutant)) {
		cancel()
	}
	if err := run(ctx, h.baseArgs("--baseline", "b.json")); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted baseline run err = %v, want context.Canceled", err)
	}
	if r := loadReport(t, reportPath); r.Baseline != nil {
		t.Errorf("interrupted run should skip evaluateBaseline, got %+v", r.Baseline)
	}
}

func TestRunSelectShardScopeErrorAndContext(t *testing.T) {
	h := newRunOrchestrationHarness(t)
	origGitRoot := gitRootFunc
	t.Cleanup(func() { gitRootFunc = origGitRoot })

	boom := errors.New("git root boom")
	var gotCtx context.Context
	gitRootFunc = func(ctx context.Context, _ string) (string, error) {
		gotCtx = ctx
		return "", boom
	}
	covCalled := false
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		covCalled = true
		return h.covFile, nil
	}

	err := run(t.Context(), h.baseArgs("--shard=1/2", "--changed-since=main"))
	if !errors.Is(err, boom) {
		t.Errorf("selectShardScope err = %v, want %v", err, boom)
	}
	if gotCtx == nil {
		t.Error("selectShardScope forwarded nil context to gitRootFunc")
	}
	if covCalled {
		t.Error("run() continued to collectCoverage after selectShardScope error")
	}
}
