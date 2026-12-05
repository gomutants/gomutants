package coverage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/gotest"
)

// testNames returns the sorted test names covering (file, line) from tm.TestRefsFor.
func testNames(tm *TestMap, file string, line int) []string {
	refs := tm.TestRefsFor(file, line)
	if len(refs) == 0 {
		return nil
	}
	names := make([]string, len(refs))
	for i, r := range refs {
		names[i] = r.Name
	}
	slices.Sort(names)
	return names
}

func importPathsOf(pkgs []Package) []string {
	out := make([]string, len(pkgs))
	for i, p := range pkgs {
		out[i] = p.ImportPath
	}
	return out
}

func TestTestMapTestRefsFor(t *testing.T) {
	tm := &TestMap{
		index: map[LinePos]map[TestRef]bool{
			{File: "f.go", Line: 10}: {{Pkg: "m/a", Name: "TestA"}: true, {Pkg: "m/b", Name: "TestB"}: true},
		},
	}

	refs := tm.TestRefsFor("f.go", 10)
	if len(refs) != 2 {
		t.Fatalf("TestRefsFor(f.go, 10) = %d refs, want 2: %v", len(refs), refs)
	}
	got := map[TestRef]bool{}
	for _, r := range refs {
		got[r] = true
	}
	if !got[TestRef{Pkg: "m/a", Name: "TestA"}] || !got[TestRef{Pkg: "m/b", Name: "TestB"}] {
		t.Errorf("TestRefsFor lost a (pkg,name) pair; got %v", refs)
	}

	if refs := tm.TestRefsFor("f.go", 99); refs != nil {
		t.Errorf("TestRefsFor(f.go, 99) = %v, want nil", refs)
	}

	var nilTm *TestMap
	if refs := nilTm.TestRefsFor("f.go", 10); refs != nil {
		t.Errorf("nil TestMap.TestRefsFor = %v, want nil", refs)
	}
}

func TestTestMapSumDurationsForRefs(t *testing.T) {
	tm := &TestMap{
		durations: map[TestRef]time.Duration{
			{Pkg: "m/a", Name: "TestA"}: 100 * time.Millisecond,
			{Pkg: "m/b", Name: "TestB"}: 200 * time.Millisecond,
		},
	}

	got, complete := tm.SumDurationsForRefs([]TestRef{{Pkg: "m/a", Name: "TestA"}, {Pkg: "m/b", Name: "TestB"}})
	if got != 300*time.Millisecond || !complete {
		t.Errorf("SumDurationsForRefs([a/A, b/B]) = (%v, %v), want (300ms, true)", got, complete)
	}

	got, complete = tm.SumDurationsForRefs([]TestRef{{Pkg: "m/a", Name: "TestA"}, {Pkg: "m/x", Name: "TestMissing"}})
	if got != 0 || complete {
		t.Errorf("SumDurationsForRefs(with missing) = (%v, %v), want (0, false)", got, complete)
	}

	got, complete = tm.SumDurationsForRefs([]TestRef{{Pkg: "m/b", Name: "TestA"}})
	if got != 0 || complete {
		t.Errorf("SumDurationsForRefs([b/A]) = (%v, %v), want (0, false)", got, complete)
	}

	got, complete = tm.SumDurationsForRefs(nil)
	if got != 0 || complete {
		t.Errorf("SumDurationsForRefs(nil) = (%v, %v), want (0, false)", got, complete)
	}

	var nilTm *TestMap
	got, complete = nilTm.SumDurationsForRefs([]TestRef{{Pkg: "m/a", Name: "TestA"}})
	if got != 0 || complete {
		t.Errorf("nil.SumDurationsForRefs = (%v, %v), want (0, false)", got, complete)
	}
}

func TestNewTestMapForTestingPopulatesAllMaps(t *testing.T) {
	tm := NewTestMapForTesting(TestMapFixture{
		Durations: map[TestRef]time.Duration{
			{Pkg: "p", Name: "TestA"}:    30 * time.Millisecond,
			{Pkg: "p", Name: "TestB"}:    70 * time.Millisecond,
			{Pkg: "q", Name: "TestA"}:    100 * time.Millisecond,
			{Pkg: "p", Name: "TestTiny"}: time.Nanosecond,
			{Pkg: "p", Name: "Test0"}:    0,
		},
		Index: map[LinePos][]TestRef{
			{File: "f.go", Line: 10}: {{Pkg: "p", Name: "TestA"}, {Pkg: "p", Name: "TestB"}},
			{File: "g.go", Line: 1}:  {{Pkg: "p", Name: "TestA"}},
		},
		Suites:   []Package{{ImportPath: "m/b"}, {ImportPath: "m/a"}},
		CrossPkg: true,
		TestDeps: map[string]map[string]bool{"m/a": {}},
		Warnings: []string{"w1", "w2"},
	})

	if got := tm.durations[TestRef{Pkg: "p", Name: "TestA"}]; got != 30*time.Millisecond {
		t.Errorf("durations[p,TestA]=%v, want 30ms", got)
	}
	if got := tm.durations[TestRef{Pkg: "q", Name: "TestA"}]; got != 100*time.Millisecond {
		t.Errorf("durations[q,TestA]=%v, want 100ms", got)
	}
	if got := tm.durations[TestRef{Pkg: "p", Name: "TestTiny"}]; got != time.Nanosecond {
		t.Errorf("durations[p,TestTiny]=%v, want 1ns", got)
	}
	if _, ok := tm.durations[TestRef{Pkg: "p", Name: "Test0"}]; ok {
		t.Error("zero duration must not be recorded")
	}
	if !tm.index[LinePos{File: "f.go", Line: 10}][TestRef{Pkg: "p", Name: "TestA"}] ||
		!tm.index[LinePos{File: "f.go", Line: 10}][TestRef{Pkg: "p", Name: "TestB"}] {
		t.Errorf("f.go:10 edges missing: %v", tm.index[LinePos{File: "f.go", Line: 10}])
	}
	if !tm.index[LinePos{File: "g.go", Line: 1}][TestRef{Pkg: "p", Name: "TestA"}] {
		t.Errorf("g.go:1 edge missing")
	}
	if !slices.Equal(importPathsOf(tm.suites), []string{"m/a", "m/b"}) || !tm.crossPkg || tm.testDeps == nil {
		t.Errorf("suites/crossPkg/deps not populated: %+v %v %v", tm.suites, tm.crossPkg, tm.testDeps)
	}
	if !slices.Equal(tm.Warnings(), []string{"w1", "w2"}) {
		t.Errorf("Warnings = %q, want [w1 w2]", tm.Warnings())
	}

	empty := NewTestMapForTesting(TestMapFixture{})
	if empty.durations == nil || empty.index == nil {
		t.Error("NewTestMapForTesting(empty) left nil internal map")
	}
}

func TestRunSoloTestsRecordsBlocksAndDurations(t *testing.T) {
	orig := runCompiledTestFunc
	t.Cleanup(func() { runCompiledTestFunc = orig })
	runCompiledTestFunc = func(_ context.Context, cp *compiledPkg, name, _ string, _ time.Duration) ([]Block, time.Duration, error) {
		if cp == nil {
			t.Errorf("runCompiledTestFunc called with nil compiledPkg for %s", name)
			return nil, 0, errors.New("nil compiledPkg")
		}
		switch name {
		case "TestNoCovButSlow":
			return nil, 50 * time.Millisecond, nil
		case "TestTiny":
			return nil, time.Nanosecond, nil
		case "TestZeroDur":
			return nil, 0, nil
		case "TestBlocks":
			return []Block{{File: "f.go", StartLine: 5, EndLine: 5, Count: 1}}, 25 * time.Millisecond, nil
		case "TestFail":
			return []Block{{File: "f.go", StartLine: 9, EndLine: 9, Count: 1}}, time.Millisecond, errors.New("failed")
		}
		return nil, 0, nil
	}

	tm := newTestMap(false)
	pkgBins := map[string]*compiledPkg{"p": {Package: Package{ImportPath: "p", Dir: t.TempDir()}, binPath: "x"}}
	tests := []TestRef{
		{Pkg: "missing", Name: "TestMissingPkg"},
		{Pkg: "p", Name: "TestNoCovButSlow"},
		{Pkg: "p", Name: "TestTiny"},
		{Pkg: "p", Name: "TestZeroDur"},
		{Pkg: "p", Name: "TestBlocks"},
		{Pkg: "p", Name: "TestBlocks"}, // duplicate observation accumulates
		{Pkg: "p", Name: "TestFail"},
	}
	tm.runSoloTests(context.Background(), tests, pkgBins, BuildOptions{TmpDir: t.TempDir(), Workers: 1})

	if got := tm.durations[TestRef{Pkg: "p", Name: "TestNoCovButSlow"}]; got != 50*time.Millisecond {
		t.Errorf("TestNoCovButSlow dur = %v, want 50ms", got)
	}
	if got := tm.durations[TestRef{Pkg: "p", Name: "TestTiny"}]; got != time.Nanosecond {
		t.Errorf("TestTiny dur = %v, want 1ns", got)
	}
	if _, ok := tm.durations[TestRef{Pkg: "p", Name: "TestZeroDur"}]; ok {
		t.Error("TestZeroDur should not record 0 duration")
	}
	if got := tm.durations[TestRef{Pkg: "p", Name: "TestBlocks"}]; got != 50*time.Millisecond {
		t.Errorf("TestBlocks dur = %v, want 50ms (25ms+25ms)", got)
	}
	if !tm.index[LinePos{File: "f.go", Line: 5}][TestRef{Pkg: "p", Name: "TestBlocks"}] {
		t.Error("TestBlocks block not indexed")
	}
	if _, ok := tm.index[LinePos{File: "f.go", Line: 9}]; ok {
		t.Error("TestFail block should not be indexed")
	}
	if _, ok := tm.durations[TestRef{Pkg: "p", Name: "TestFail"}]; ok {
		t.Error("TestFail duration should not be recorded")
	}
}

func TestRunSoloTestsReturnsImmediatelyOnCancelledCtx(t *testing.T) {
	orig := runCompiledTestFunc
	t.Cleanup(func() { runCompiledTestFunc = orig })
	var calls atomic.Int32
	runCompiledTestFunc = func(context.Context, *compiledPkg, string, string, time.Duration) ([]Block, time.Duration, error) {
		calls.Add(1)
		return nil, 0, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	tm := newTestMap(false)
	pkgBins := map[string]*compiledPkg{"pkg1": {Package: Package{ImportPath: "pkg1", Dir: t.TempDir()}, binPath: "x"}}
	tm.runSoloTests(ctx, []TestRef{{Name: "TestA", Pkg: "pkg1"}}, pkgBins, BuildOptions{TmpDir: t.TempDir(), Workers: 1})

	if got := calls.Load(); got != 0 {
		t.Errorf("runCompiledTestFunc called %d times after cancel, want 0", got)
	}
}

func TestRunSoloTestsSkipsStalledPackages(t *testing.T) {
	orig := runCompiledTestFunc
	t.Cleanup(func() { runCompiledTestFunc = orig })
	var ran []string
	runCompiledTestFunc = func(_ context.Context, cp *compiledPkg, name, _ string, _ time.Duration) ([]Block, time.Duration, error) {
		if cp == nil {
			t.Errorf("runCompiledTestFunc called with nil compiledPkg for %s", name)
			return nil, 0, errors.New("nil compiledPkg")
		}
		ran = append(ran, name)
		switch name {
		case "TestHang":
			return nil, time.Second, fmt.Errorf("%s: %w after 1s", name, errSoloTimeout)
		case "TestFail":
			return nil, time.Millisecond, errors.New("TestFail failed when run alone")
		}
		return nil, time.Millisecond, nil
	}

	entries := []TestRef{
		{Name: "TestFail", Pkg: "q"},
		{Name: "TestQ", Pkg: "q"},
		{Name: "TestHang", Pkg: "p"},
		{Name: "TestP", Pkg: "p"},
		{Name: "TestX", Pkg: "x"},
	}
	tm := newTestMap(false)
	tm.runSoloTests(context.Background(), entries, map[string]*compiledPkg{"p": {}, "q": {}, "x": {}}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})

	if want := []string{"TestFail", "TestQ", "TestHang", "TestX"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v, want %v", ran, want)
	}
	if _, ok := tm.durations[TestRef{Pkg: "q", Name: "TestQ"}]; !ok {
		t.Error("TestQ missing from durations")
	}
	if _, ok := tm.durations[TestRef{Pkg: "x", Name: "TestX"}]; !ok {
		t.Error("TestX missing from durations")
	}
	if len(tm.durations) != 2 {
		t.Errorf("durations = %v, want only TestQ and TestX", tm.durations)
	}
}

func TestAddBlocksContinuesPastCount0(t *testing.T) {
	tm := newTestMap(false)
	tm.addBlocks(TestRef{Pkg: "p", Name: "TestX"}, []Block{
		{File: "f.go", StartLine: 1, EndLine: 1, Count: 0},
		{File: "f.go", StartLine: 10, EndLine: 10, Count: 1},
	})
	if _, ok := tm.index[LinePos{File: "f.go", Line: 10}]; !ok {
		t.Errorf("index missing f.go:10 — addBlocks must continue past Count==0")
	}
}

func TestBuildPkgBinsSkipsCompileFailure(t *testing.T) {
	orig := compileTestBinaryFunc
	defer func() { compileTestBinaryFunc = orig }()
	compileFailed := errors.New("compile failed")
	compileTestBinaryFunc = func(_ context.Context, _ string, _ BuildOptions, pkg Package) (*compiledPkg, error) {
		switch pkg.ImportPath {
		case "fail":
			return nil, compileFailed
		case "notests":
			return nil, fmt.Errorf("test binary missing for notests: %w", errNoTestBinary)
		}
		return &compiledPkg{Package: pkg, binPath: "x"}, nil
	}

	bins, failures := buildPkgBins(context.Background(), "", BuildOptions{}, []Package{
		{ImportPath: "fail"},
		{ImportPath: "notests"},
		{ImportPath: "ok"},
	})

	if _, ok := bins["fail"]; ok {
		t.Errorf("pkgBins should not contain failed pkg; got %v", bins)
	}
	if _, ok := bins["ok"]; !ok {
		t.Errorf("pkgBins should contain ok pkg; got %v", bins)
	}
	if len(failures) != 1 || failures[0].err != compileFailed || failures[0].pkg.ImportPath != "fail" {
		t.Errorf("failures = %v, want only the compile failure", failures)
	}
}

func TestCompileTestBinaryReturnsErrOnRunFailure(t *testing.T) {
	tmpDir := t.TempDir()
	pkg := Package{ImportPath: "definitely.not.a.real/pkg/zzz", Dir: t.TempDir()}

	cp, err := compileTestBinary(context.Background(), pkg.Dir, BuildOptions{TmpDir: tmpDir}, pkg)
	if err == nil {
		t.Errorf("expected error from cmd.Run failure, got nil with cp=%+v", cp)
	}
	if err != nil && !strings.Contains(err.Error(), "go test -c") {
		t.Errorf("error should wrap `go test -c` failure, got: %v", err)
	}
	if errors.Is(err, errNoTestBinary) {
		t.Errorf("failed compile must not read as no test files: %v", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("error should wrap *exec.ExitError, got: %v", err)
	}
}

func TestCompileTestBinaryReturnsErrOnMissingBinary(t *testing.T) {
	dir := setupTestProject(t)
	tmpDir := t.TempDir()

	orig := statFileFunc
	defer func() { statFileFunc = orig }()
	statErr := errors.New("injected missing-binary")
	statFileFunc = func(string) (os.FileInfo, error) {
		return nil, statErr
	}

	cp, err := compileTestBinary(context.Background(), dir, BuildOptions{TmpDir: tmpDir}, Package{ImportPath: "testmod", Dir: dir})
	if err == nil {
		t.Errorf("expected error when statFileFunc fails, got nil with cp=%+v", cp)
	}
	if err != nil && !strings.Contains(err.Error(), "test binary missing") {
		t.Errorf("error should wrap missing-binary failure, got: %v", err)
	}
	if !errors.Is(err, errNoTestBinary) || !errors.Is(err, statErr) {
		t.Errorf("missing binary must wrap errNoTestBinary and statErr: %v", err)
	}
}

func TestRunCompiledTestUsesPkgDirAsCwd(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module cwdmod\n\ngo 1.26\n",
		"lib.go": "package cwdmod\n\nfunc Touch() {}\n",
		"lib_test.go": `package cwdmod
import (
	"os"
	"testing"
)
func TestNeedsCwd(t *testing.T) {
	Touch()
	if _, err := os.Stat("testdata/sample.txt"); err != nil {
		t.Fatalf("relative path resolved against wrong cwd: %v", err)
	}
}
`,
		"testdata/sample.txt": "ok\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tmpDir := t.TempDir()
	cp, err := compileTestBinary(context.Background(), dir, BuildOptions{TmpDir: tmpDir}, Package{ImportPath: "cwdmod", Dir: dir})
	if err != nil {
		t.Fatalf("compileTestBinary: %v", err)
	}

	blocks, _, _ := runCompiledTest(context.Background(), cp, "TestNeedsCwd", filepath.Join(tmpDir, "cwd.cov"), 0)
	if len(blocks) == 0 {
		t.Error("expected coverage blocks when cwd == cp.Dir")
	}
}

func TestBuildTestMapContinuesPastFailedCompile(t *testing.T) {
	failDir := t.TempDir()
	ran := stubBuildTestMapDeps(t, nil, []Package{
		{ImportPath: "pkg.fail", Dir: failDir},
		{ImportPath: "pkg.ok", Dir: t.TempDir()},
	})
	listTestsFunc = func(_ context.Context, bins map[string]*compiledPkg, _ time.Duration, _ int) ([]TestRef, []error) {
		var tests []TestRef
		for pkg := range bins {
			tests = append(tests, TestRef{Name: "TestA", Pkg: pkg})
		}
		return tests, nil
	}
	compileTestBinaryFunc = func(_ context.Context, _ string, _ BuildOptions, pkg Package) (*compiledPkg, error) {
		if pkg.ImportPath == "pkg.fail" {
			return nil, errors.New("compile failed")
		}
		return &compiledPkg{Package: pkg, binPath: "x"}, nil
	}

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err != nil {
		t.Fatalf("BuildTestMap: %v", err)
	}
	if got := atomic.LoadInt32(ran); got != 1 {
		t.Errorf("runCompiledTestFunc called %d times, want 1", got)
	}
	if got, want := tm.SuitePkgs("pkg.fail"), []Package{{ImportPath: "pkg.fail", Dir: failDir}}; !slices.Equal(got, want) {
		t.Errorf("SuitePkgs(pkg.fail) = %+v, want %+v", got, want)
	}
}

func TestBuildTestMapCrossPkgFollowsCoverPkg(t *testing.T) {
	for _, coverPkg := range []string{"", "./..."} {
		stubBuildTestMapDeps(t, nil, []Package{
			{ImportPath: "pkg.a", Dir: t.TempDir()},
			{ImportPath: "pkg.b", Dir: t.TempDir()},
		})

		tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{CoverPkg: coverPkg, TmpDir: t.TempDir(), Workers: 1})
		if err != nil {
			t.Fatalf("BuildTestMap(coverpkg=%q): %v", coverPkg, err)
		}
		got := len(tm.SuitePkgs("pkg.b"))
		if want := map[string]int{"": 1, "./...": 2}[coverPkg]; got != want {
			t.Errorf("coverpkg=%q: SuitePkgs(pkg.b) has %d packages, want %d", coverPkg, got, want)
		}
	}
}

func TestBuildTestMapReadsTestDeps(t *testing.T) {
	stubBuildTestMapDeps(t, nil, []Package{
		{ImportPath: "pkg.fail", Dir: t.TempDir()},
		{ImportPath: "pkg.ok", Dir: t.TempDir()},
		{ImportPath: "pkg.dep", Dir: t.TempDir()},
	})
	compileTestBinaryFunc = func(_ context.Context, _ string, _ BuildOptions, pkg Package) (*compiledPkg, error) {
		if pkg.ImportPath == "pkg.fail" {
			return nil, errors.New("compile failed")
		}
		return &compiledPkg{Package: pkg, binPath: "x"}, nil
	}
	var calls []string
	testDepsFunc = func(_ context.Context, _ string, opts BuildOptions, pkgs []string) (map[string]map[string]bool, error) {
		calls = append(calls, opts.Tags+" "+strings.Join(pkgs, " "))
		return map[string]map[string]bool{"pkg.fail": {"pkg.dep": true}, "pkg.ok": {}, "pkg.dep": {}}, nil
	}

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{CoverPkg: "./...", Tags: "t", TmpDir: t.TempDir(), Workers: 1})
	if err != nil {
		t.Fatalf("BuildTestMap: %v", err)
	}
	if !slices.Equal(calls, []string{"t pkg.dep pkg.fail pkg.ok"}) {
		t.Errorf("testDeps calls = %q, want one for every package with the tags", calls)
	}
	if got := importPathsOf(tm.SuitePkgs("pkg.dep")); !slices.Equal(got, []string{"pkg.dep", "pkg.fail"}) {
		t.Errorf("SuitePkgs(pkg.dep) = %v, want [pkg.dep pkg.fail]", got)
	}
	if got := importPathsOf(tm.SuitePkgs("pkg.ok")); !slices.Equal(got, []string{"pkg.ok"}) {
		t.Errorf("SuitePkgs(pkg.ok) = %v, want [pkg.ok]", got)
	}
}

func TestSuites(t *testing.T) {
	if got := (*TestMap)(nil).Suites(); got != nil {
		t.Errorf("nil map: Suites = %+v, want nil", got)
	}
	a, b := Package{ImportPath: "m/a", Dir: "/a"}, Package{ImportPath: "m/b", Dir: "/b"}
	tm := NewTestMapForTesting(TestMapFixture{Suites: []Package{b, a}})
	got := tm.Suites()
	if want := []Package{a, b}; !slices.Equal(got, want) {
		t.Fatalf("Suites = %+v, want %+v", got, want)
	}
	got[0] = b
	if again := tm.Suites(); again[0] != a {
		t.Errorf("Suites after mutating returned slice = %+v, want unchanged", again)
	}
}

func TestTestBinaryCmdEnv(t *testing.T) {
	goroot, dir := filepath.Join("g", "root"), filepath.Join("pkg", "dir")
	cp := &compiledPkg{Package: Package{Dir: dir}, binPath: "bin", goroot: goroot}
	got := testBinaryCmd(context.Background(), cp, nil).Env
	if want := gotest.BinaryEnv(dir, goroot); !slices.Equal(got, want) {
		t.Errorf("testBinaryCmd Env = %q, want %q", got, want)
	}
}

func TestSuiteDir(t *testing.T) {
	if dir, ok := (*TestMap)(nil).SuiteDir("m/a"); dir != "" || ok {
		t.Errorf("nil map: SuiteDir = (%q, %v), want none", dir, ok)
	}
	a := Package{ImportPath: "m/a", Dir: "/a"}
	b := Package{ImportPath: "m/b", Dir: "/b"}
	c := Package{ImportPath: "m/c", Dir: "/c"}
	tm := NewTestMapForTesting(TestMapFixture{Suites: []Package{c, a, b}})
	cases := []struct {
		pkg, want string
		ok        bool
	}{
		{"m/a", "/a", true},
		{"m/b", "/b", true},
		{"m/c", "/c", true},
		{"m/0", "", false},
		{"m/ab", "", false},
		{"m/d", "", false},
	}
	for _, tc := range cases {
		if dir, ok := tm.SuiteDir(tc.pkg); dir != tc.want || ok != tc.ok {
			t.Errorf("SuiteDir(%s) = (%q, %v), want (%q, %v)", tc.pkg, dir, ok, tc.want, tc.ok)
		}
	}
}

func TestSuitePkgs(t *testing.T) {
	a := Package{ImportPath: "m/a", Dir: "/a"}
	b := Package{ImportPath: "m/b", Dir: "/b"}
	c := Package{ImportPath: "m/c", Dir: "/c"}
	own := NewTestMapForTesting(TestMapFixture{Suites: []Package{c, a}})
	cross := NewTestMapForTesting(TestMapFixture{CrossPkg: true, Suites: []Package{c, a, b}})
	linked := NewTestMapForTesting(TestMapFixture{
		CrossPkg: true,
		TestDeps: map[string]map[string]bool{"m/a": {"m/x": true}, "m/b": {}},
		Suites:   []Package{c, a, b},
	})
	cases := []struct {
		name string
		tm   *TestMap
		pkg  string
		want []Package
	}{
		{"own package", own, "m/a", []Package{a}},
		{"own package without tests", own, "m/b", nil},
		{"cross-package: links unknown, every package, sorted", cross, "m/z", []Package{a, b, c}},
		{"cross-package: linking packages and unknown links", linked, "m/x", []Package{a, c}},
		{"cross-package: own package even when not linked", linked, "m/b", []Package{b, c}},
		{"nil map", nil, "m/a", nil},
	}
	for _, tc := range cases {
		if got := tc.tm.SuitePkgs(tc.pkg); !slices.Equal(got, tc.want) {
			t.Errorf("%s: SuitePkgs(%q) = %+v, want %+v", tc.name, tc.pkg, got, tc.want)
		}
	}
}

func TestTestArgsAccessor(t *testing.T) {
	if args, ok := (*TestMap)(nil).TestArgs(); args != nil || ok {
		t.Errorf("nil map: TestArgs = (%v, %v), want (nil, false)", args, ok)
	}
	if args, ok := newTestMap(false).TestArgs(); args != nil || ok {
		t.Errorf("unset map: TestArgs = (%v, %v), want (nil, false)", args, ok)
	}
	tm := &TestMap{testArgs: []string{"-test.short=true"}, hasTestArgs: true}
	got, ok := tm.TestArgs()
	if !ok || !slices.Equal(got, []string{"-test.short=true"}) {
		t.Fatalf("TestArgs = (%q, %v), want ([-test.short=true], true)", got, ok)
	}
	got[0] = "mutated"
	if again, _ := tm.TestArgs(); again[0] != "-test.short=true" {
		t.Errorf("TestArgs returned aliased slice: %q", again)
	}
}

// stubBuildTestMapDeps swaps BuildTestMap's go-tool seams for stubs.
func stubBuildTestMapDeps(t *testing.T, tests []TestRef, resolved []Package) *int32 {
	t.Helper()
	origCompile := compileTestBinaryFunc
	origResolve := resolvePackagesFunc
	origList := listTestsFunc
	origRun := runCompiledTestFunc
	origDeps := testDepsFunc
	origGroup := runGroupFunc
	t.Cleanup(func() {
		runGroupFunc = origGroup
		compileTestBinaryFunc = origCompile
		resolvePackagesFunc = origResolve
		listTestsFunc = origList
		runCompiledTestFunc = origRun
		testDepsFunc = origDeps
	})
	testDepsFunc = func(context.Context, string, BuildOptions, []string) (map[string]map[string]bool, error) {
		return nil, errors.New("deps not stubbed")
	}
	runGroupFunc = func(context.Context, *compiledPkg, []string, time.Duration) groupResult {
		return groupPassed
	}
	resolvePackagesFunc = func(_ context.Context, _ string, _ []string, _ string) ([]Package, error) {
		return resolved, nil
	}
	listTestsFunc = func(context.Context, map[string]*compiledPkg, time.Duration, int) ([]TestRef, []error) {
		return tests, nil
	}
	compileTestBinaryFunc = func(_ context.Context, _ string, _ BuildOptions, pkg Package) (*compiledPkg, error) {
		return &compiledPkg{Package: pkg, binPath: "x"}, nil
	}
	var ran int32
	runCompiledTestFunc = func(_ context.Context, _ *compiledPkg, _, _ string, _ time.Duration) ([]Block, time.Duration, error) {
		atomic.AddInt32(&ran, 1)
		return nil, time.Millisecond, nil
	}
	return &ran
}

func TestBuildTestMapErrorsWhenNothingCompiles(t *testing.T) {
	ran := stubBuildTestMapDeps(t, nil, []Package{
		{ImportPath: "example.com/x", Dir: t.TempDir()},
		{ImportPath: "example.com/y", Dir: t.TempDir()},
	})
	boom := errors.New("boom")
	compileTestBinaryFunc = func(_ context.Context, _ string, _ BuildOptions, pkg Package) (*compiledPkg, error) {
		return nil, fmt.Errorf("go test -c %s: %w", pkg.ImportPath, boom)
	}
	listed := false
	listTestsFunc = func(context.Context, map[string]*compiledPkg, time.Duration, int) ([]TestRef, []error) {
		listed = true
		return nil, nil
	}

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err == nil || tm != nil {
		t.Fatalf("BuildTestMap = (%v, %v), want (nil, err)", tm, err)
	}
	if !strings.Contains(err.Error(), "2 packages failed") || !strings.Contains(err.Error(), "go test -c example.com/x: boom") {
		t.Errorf("error %q should give the failure count and the first failure", err)
	}
	if !errors.Is(err, boom) {
		t.Errorf("error %q should wrap the first failure", err)
	}
	if listed || atomic.LoadInt32(ran) != 0 {
		t.Errorf("listed=%v runs=%d after every compile failed, want neither", listed, atomic.LoadInt32(ran))
	}
}

func TestBuildTestMapNoTestFilesIsNotAnError(t *testing.T) {
	stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "example.com/x", Dir: t.TempDir()}})
	compileTestBinaryFunc = func(context.Context, string, BuildOptions, Package) (*compiledPkg, error) {
		return nil, fmt.Errorf("test binary missing: %w", errNoTestBinary)
	}

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err != nil || tm == nil {
		t.Fatalf("BuildTestMap with no test files = (%v, %v), want non-nil map and nil err", tm, err)
	}
}

func TestBuildTestMapReportsCancellationDuringCompile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "example.com/x", Dir: t.TempDir()}})
	compileTestBinaryFunc = func(context.Context, string, BuildOptions, Package) (*compiledPkg, error) {
		cancel()
		return nil, errors.New("signal: killed")
	}

	tm, err := BuildTestMap(ctx, t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err != context.Canceled || tm != nil || atomic.LoadInt32(ran) != 0 {
		t.Errorf("BuildTestMap = (%v, %v, runs=%d), want (nil, context.Canceled, 0)", tm, err, atomic.LoadInt32(ran))
	}
}

func TestBuildTestMapReportsCancellationDuringListing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "example.com/x", Dir: t.TempDir()}})
	listTestsFunc = func(context.Context, map[string]*compiledPkg, time.Duration, int) ([]TestRef, []error) {
		cancel()
		return nil, []error{errors.New("example.com/x: signal: killed")}
	}

	tm, err := BuildTestMap(ctx, t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err != context.Canceled || tm != nil || atomic.LoadInt32(ran) != 0 {
		t.Errorf("BuildTestMap = (%v, %v, runs=%d), want (nil, context.Canceled, 0)", tm, err, atomic.LoadInt32(ran))
	}
}

func TestBuildTestMapKeepsUnlistedPackages(t *testing.T) {
	badDir := t.TempDir()
	ran := stubBuildTestMapDeps(t, nil, []Package{
		{ImportPath: "example.com/bad", Dir: badDir},
		{ImportPath: "example.com/ok", Dir: t.TempDir()},
	})
	listTestsFunc = func(context.Context, map[string]*compiledPkg, time.Duration, int) ([]TestRef, []error) {
		return []TestRef{{Name: "TestA", Pkg: "example.com/ok"}}, []error{errors.New("example.com/bad: listing its tests failed")}
	}

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err != nil {
		t.Fatalf("BuildTestMap: %v", err)
	}
	if got, want := tm.SuitePkgs("example.com/bad"), []Package{{ImportPath: "example.com/bad", Dir: badDir}}; !slices.Equal(got, want) {
		t.Errorf("SuitePkgs(bad) = %+v, want %+v", got, want)
	}
	if got := atomic.LoadInt32(ran); got != 1 {
		t.Errorf("runCompiledTestFunc called %d times, want 1", got)
	}
	want := []string{"listing the tests of 1 packages failed, so their mutants run their whole suites; first failure: example.com/bad: listing its tests failed"}
	if got := tm.Warnings(); !slices.Equal(got, want) {
		t.Errorf("Warnings = %q, want %q", got, want)
	}
}

func TestBuildTestMapErrorsWhenNothingLists(t *testing.T) {
	ran := stubBuildTestMapDeps(t, nil, []Package{
		{ImportPath: "example.com/x", Dir: t.TempDir()},
		{ImportPath: "example.com/y", Dir: t.TempDir()},
	})
	boom := errors.New("boom")
	listTestsFunc = func(context.Context, map[string]*compiledPkg, time.Duration, int) ([]TestRef, []error) {
		return nil, []error{fmt.Errorf("example.com/x: %w", boom), errors.New("example.com/y: boom")}
	}

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if tm != nil || err == nil {
		t.Fatalf("BuildTestMap = (%v, %v), want an error and no map", tm, err)
	}
	if got, want := err.Error(), "no tests listed (2 packages failed); first failure: example.com/x: boom"; got != want {
		t.Errorf("error %q, want %q", got, want)
	}
	if !errors.Is(err, boom) {
		t.Errorf("error %q should wrap the first failure", err)
	}
	if got := atomic.LoadInt32(ran); got != 0 {
		t.Errorf("runCompiledTestFunc called %d times, want 0", got)
	}
}

func TestBuildTestMapKeepsSuitesWhenNothingRoutes(t *testing.T) {
	xDir, yDir := t.TempDir(), t.TempDir()
	resolved := []Package{{ImportPath: "example.com/x", Dir: xDir}, {ImportPath: "example.com/y", Dir: yDir}}
	suites := []Package{{ImportPath: "example.com/x", Dir: xDir}, {ImportPath: "example.com/y", Dir: yDir}}
	boom := errors.New("boom")
	cases := []struct {
		name  string
		opts  BuildOptions
		fail  func()
		cause string
	}{
		{"nothing compiles", BuildOptions{}, func() {
			compileTestBinaryFunc = func(_ context.Context, _ string, _ BuildOptions, pkg Package) (*compiledPkg, error) {
				return nil, fmt.Errorf("go test -c %s: %w", pkg.ImportPath, boom)
			}
		}, "no test binary compiled (2 packages failed); first failure: go test -c example.com/x: boom"},
		{"test-binary arguments unread", BuildOptions{TestFlags: []string{"-short"}}, func() {
			testBinaryArgsFunc = func(context.Context, string, string, string, string, []string) ([]string, error) { return nil, boom }
		}, "reading the test-binary arguments for --test-flags: boom"},
		{"nothing lists", BuildOptions{}, func() {
			listTestsFunc = func(context.Context, map[string]*compiledPkg, time.Duration, int) ([]TestRef, []error) {
				return nil, []error{fmt.Errorf("example.com/x: %w", boom), errors.New("example.com/y: boom")}
			}
		}, "no tests listed (2 packages failed); first failure: example.com/x: boom"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ran := stubBuildTestMapDeps(t, nil, resolved)
			origArgs := testBinaryArgsFunc
			t.Cleanup(func() { testBinaryArgsFunc = origArgs })
			c.fail()

			opts := c.opts
			opts.CoverPkg, opts.TmpDir, opts.Workers = "./...", t.TempDir(), 1
			tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, opts)
			checkUnroutedMap(t, tm, err, suites, c.cause)
			if got := atomic.LoadInt32(ran); got != 0 {
				t.Errorf("runCompiledTestFunc called %d times, want 0", got)
			}
		})
	}
}

func checkUnroutedMap(t *testing.T, tm *TestMap, err error, suites []Package, cause string) {
	t.Helper()
	if err != nil || tm == nil {
		t.Fatalf("BuildTestMap = (%v, %v), want a map", tm, err)
	}
	for _, pkg := range []string{"example.com/x", "example.com/y", "example.com/lib"} {
		if got := tm.SuitePkgs(pkg); !slices.Equal(got, suites) {
			t.Errorf("SuitePkgs(%s) = %+v, want every suite %+v", pkg, got, suites)
		}
	}
	want := []string{"routing mutants to their covering tests failed, so each runs its own package's whole suite and every survivor is re-checked against every package's suite: " + cause}
	if got := tm.Warnings(); !slices.Equal(got, want) {
		t.Errorf("Warnings = %q, want %q", got, want)
	}
}

func TestBuildTestMapWarnsWithoutTestDeps(t *testing.T) {
	stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "pkg.a", Dir: t.TempDir()}})
	opts := BuildOptions{CoverPkg: "./...", TmpDir: t.TempDir(), Workers: 1}
	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, opts)
	if err != nil {
		t.Fatalf("BuildTestMap: %v", err)
	}
	want := []string{"reading what each package's tests link failed, so every survivor is re-checked against every package's suite: deps not stubbed"}
	if got := tm.Warnings(); !slices.Equal(got, want) {
		t.Errorf("Warnings = %q, want %q", got, want)
	}

	testDepsFunc = func(context.Context, string, BuildOptions, []string) (map[string]map[string]bool, error) {
		return map[string]map[string]bool{"pkg.a": {}}, nil
	}
	if tm, err = BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, opts); err != nil || tm.Warnings() != nil {
		t.Errorf("BuildTestMap = (warnings %q, %v), want no warnings", tm.Warnings(), err)
	}
}

func TestListTestsSortsFailures(t *testing.T) {
	orig := listBinTestsFunc
	t.Cleanup(func() { listBinTestsFunc = orig })
	boom := errors.New("boom")
	listBinTestsFunc = func(_ context.Context, cp *compiledPkg, _ time.Duration) ([]string, error) {
		if cp.ImportPath == "ok" {
			return []string{"TestA"}, nil
		}
		return nil, boom
	}
	bins := map[string]*compiledPkg{}
	for _, p := range []string{"d", "b", "ok", "c", "a"} {
		bins[p] = &compiledPkg{Package: Package{ImportPath: p}}
	}
	tests, failures := listTests(context.Background(), bins, 0, 3)
	if !slices.Equal(tests, []TestRef{{Name: "TestA", Pkg: "ok"}}) {
		t.Errorf("tests = %+v, want ok's TestA", tests)
	}
	var got []string
	for _, f := range failures {
		got = append(got, f.Error())
		if !errors.Is(f, boom) {
			t.Errorf("failure %q should wrap boom", f)
		}
	}
	if want := []string{"a: boom", "b: boom", "c: boom", "d: boom"}; !slices.Equal(got, want) {
		t.Errorf("failures = %q, want %q", got, want)
	}
}

func TestListTestsBoundsConcurrency(t *testing.T) {
	orig := listBinTestsFunc
	t.Cleanup(func() { listBinTestsFunc = orig })
	var (
		mu           sync.Mutex
		active, peak int
		two          = make(chan struct{})
		closeTwo     sync.Once
	)
	listBinTestsFunc = func(_ context.Context, cp *compiledPkg, _ time.Duration) ([]string, error) {
		mu.Lock()
		active++
		peak = max(peak, active)
		if active == 2 {
			closeTwo.Do(func() { close(two) })
		}
		mu.Unlock()
		select {
		case <-two:
		case <-time.After(5 * time.Second):
		}
		mu.Lock()
		active--
		mu.Unlock()
		return []string{"Test" + cp.ImportPath}, nil
	}
	bins := map[string]*compiledPkg{}
	for _, p := range []string{"A", "B", "C", "D"} {
		bins[p] = &compiledPkg{Package: Package{ImportPath: p}}
	}

	var tests []TestRef
	runWithDeadline(t, 5*time.Second, func() {
		tests, _ = listTests(context.Background(), bins, 0, 2)
	})
	if peak != 2 {
		t.Errorf("peak concurrent listings = %d, want 2", peak)
	}
	if len(tests) != 4 {
		t.Errorf("listTests = %+v, want 4 tests", tests)
	}
}

func TestBuildTestMapForwardsTestTimeout(t *testing.T) {
	const timeout = 7 * time.Second
	stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "example.com/x", Dir: t.TempDir()}})
	var listTimeout, runTimeout time.Duration
	var listWorkers int
	listTestsFunc = func(_ context.Context, _ map[string]*compiledPkg, d time.Duration, workers int) ([]TestRef, []error) {
		listTimeout, listWorkers = d, workers
		return []TestRef{{Name: "TestA", Pkg: "example.com/x"}}, nil
	}
	runCompiledTestFunc = func(_ context.Context, _ *compiledPkg, _, _ string, d time.Duration) ([]Block, time.Duration, error) {
		runTimeout = d
		return nil, time.Millisecond, nil
	}

	if _, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 3, TestTimeout: timeout}); err != nil {
		t.Fatalf("BuildTestMap: %v", err)
	}
	if listWorkers != 3 {
		t.Errorf("listing ran with %d workers, want 3", listWorkers)
	}
	if listTimeout != timeout || runTimeout != timeout {
		t.Errorf("list timeout %v, run timeout %v; want both %v", listTimeout, runTimeout, timeout)
	}
}

func TestWithTestTimeout(t *testing.T) {
	ctx, cancel := withTestTimeout(context.Background(), 0)
	defer cancel()
	if _, ok := ctx.Deadline(); ok || ctx.Err() != nil {
		t.Errorf("timeout 0: ctx has deadline or err=%v, want unbounded", ctx.Err())
	}

	ctx, cancel = withTestTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Error("timeout 1ns: ctx has no deadline")
	}
}

func TestBuildTestMapNoListedTestsIsNotAnError(t *testing.T) {
	stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "example.com/x", Dir: t.TempDir()}})

	tm, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1})
	if err != nil || tm == nil {
		t.Fatalf("BuildTestMap with no listed tests = (%v, %v)", tm, err)
	}
}

func TestParseTestList(t *testing.T) {
	out := "partialTestOne\n" +
		"TestTwo\n" +
		"BenchmarkX\n" +
		"BenchmarkTestY\n" +
		"FuzzF\n" +
		"ExampleA\n" +
		"2026/10/07 12:00:00 connecting to db\n" +
		"TestÜber_2\n" +
		"  TestPadded \n" +
		"log: also ends in TestTwo\n" +
		"\n" +
		"Test"
	want := []string{"TestTwo", "FuzzF", "ExampleA", "TestÜber_2", "TestPadded", "Test"}
	if names := parseTestList(out); !slices.Equal(names, want) {
		t.Errorf("parseTestList names = %q, want %q", names, want)
	}
}

func stubTestArgsBins() map[string]*compiledPkg {
	return map[string]*compiledPkg{
		"m/b": {Package: Package{ImportPath: "m/b"}},
		"m/a": {Package: Package{ImportPath: "m/a"}},
		"m/c": {Package: Package{ImportPath: "m/c"}},
	}
}

func stubTestBinaryArgs(t *testing.T, fn func(context.Context, string, string, string, string, []string) ([]string, error)) {
	t.Helper()
	orig := testBinaryArgsFunc
	t.Cleanup(func() { testBinaryArgsFunc = orig })
	testBinaryArgsFunc = fn
}

func TestSetTestArgs(t *testing.T) {
	t.Run("no flags", testSetTestArgsNoFlags)
	t.Run("no binaries", testSetTestArgsNoBinaries)
	t.Run("resolves once and attaches to all", testSetTestArgsResolves)
	t.Run("build error stops tests", testSetTestArgsBuildError)
}

func testSetTestArgsNoFlags(t *testing.T) {
	var calls []string
	stubTestBinaryArgs(t, func(_ context.Context, _, _, pkg, tags string, flags []string) ([]string, error) {
		calls = append(calls, pkg+" "+tags+" "+strings.Join(flags, " "))
		return []string{"-test.short=true"}, nil
	})
	tm := newTestMap(false)
	b := stubTestArgsBins()
	if err := tm.setTestArgs(context.Background(), "", BuildOptions{}, b); err != nil || len(calls) != 0 || b["m/a"].testArgs != nil {
		t.Errorf("no flags: err %v, calls %v, args %v", err, calls, b["m/a"].testArgs)
	}
	if args, ok := tm.TestArgs(); !ok || args != nil {
		t.Errorf("no flags: TestArgs = (%v, %v), want (nil, true)", args, ok)
	}
}

func testSetTestArgsNoBinaries(t *testing.T) {
	var calls []string
	stubTestBinaryArgs(t, func(_ context.Context, _, _, pkg, tags string, flags []string) ([]string, error) {
		calls = append(calls, pkg+" "+tags+" "+strings.Join(flags, " "))
		return []string{"-test.short=true"}, nil
	})
	tm := newTestMap(false)
	if err := tm.setTestArgs(context.Background(), "", BuildOptions{TestFlags: []string{"-short"}}, nil); err != nil || len(calls) != 0 {
		t.Errorf("no binaries: err %v, calls %v", err, calls)
	}
	if _, ok := tm.TestArgs(); ok {
		t.Error("no binaries: TestArgs should report false")
	}
}

func testSetTestArgsResolves(t *testing.T) {
	var calls []string
	stubTestBinaryArgs(t, func(_ context.Context, _, _, pkg, tags string, flags []string) ([]string, error) {
		calls = append(calls, pkg+" "+tags+" "+strings.Join(flags, " "))
		return []string{"-test.short=true"}, nil
	})
	tm := newTestMap(false)
	b := stubTestArgsBins()
	if err := tm.setTestArgs(context.Background(), "", BuildOptions{Tags: "t", TestFlags: []string{"-short"}}, b); err != nil {
		t.Fatalf("setTestArgs: %v", err)
	}
	if !slices.Equal(calls, []string{"m/a t -short"}) {
		t.Errorf("go test -n calls = %q, want [m/a t -short]", calls)
	}
	for pkg, cp := range b {
		if !slices.Equal(cp.testArgs, []string{"-test.short=true"}) {
			t.Errorf("%s testArgs = %q, want [-test.short=true]", pkg, cp.testArgs)
		}
	}
	if got, ok := tm.TestArgs(); !ok || !slices.Equal(got, []string{"-test.short=true"}) {
		t.Errorf("TestArgs = (%q, %v), want ([-test.short=true], true)", got, ok)
	}
}

func testSetTestArgsBuildError(t *testing.T) {
	boom := errors.New("boom")
	stubTestBinaryArgs(t, func(context.Context, string, string, string, string, []string) ([]string, error) { return nil, boom })
	ran := stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "m/a", Dir: t.TempDir()}})
	if _, err := BuildTestMap(context.Background(), "", []string{"./..."}, BuildOptions{TmpDir: t.TempDir(), Workers: 1, TestFlags: []string{"-short"}}); !errors.Is(err, boom) || !strings.Contains(err.Error(), "--test-flags") {
		t.Errorf("BuildTestMap error = %v, want wrapped failure", err)
	}
	if atomic.LoadInt32(ran) != 0 {
		t.Error("tests ran after test-binary arguments couldn't be read")
	}
}

func TestBuildTestMapReadsTestDepsOnlyWhenNeeded(t *testing.T) {
	for coverPkg, want := range map[string]int{"": 0, "./...": 1} {
		stubBuildTestMapDeps(t, nil, []Package{{ImportPath: "pkg.a", Dir: t.TempDir()}})
		calls := 0
		testDepsFunc = func(context.Context, string, BuildOptions, []string) (map[string]map[string]bool, error) {
			calls++
			return nil, nil
		}
		if _, err := BuildTestMap(context.Background(), t.TempDir(), []string{"./..."}, BuildOptions{CoverPkg: coverPkg, TmpDir: t.TempDir(), Workers: 1}); err != nil {
			t.Fatalf("coverpkg=%q: BuildTestMap: %v", coverPkg, err)
		}
		if calls != want {
			t.Errorf("coverpkg=%q: testDeps called %d times, want %d", coverPkg, calls, want)
		}
	}
}
