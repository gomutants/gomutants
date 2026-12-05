package coverage

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gomutants/gomutants/internal/gotest"
	"github.com/gomutants/gomutants/internal/proctree"
)

const tagsBuildFlag = "-tags="

// Function variables for testing.
var (
	resolvePackagesFunc   = resolvePackages
	listTestsFunc         = listTests
	listBinTestsFunc      = listBinTests
	testBinaryArgsFunc    = gotest.BinaryArgs
	testDepsFunc          = testDeps
	parseFileFunc         = ParseFile
	compileTestBinaryFunc = compileTestBinary
	runCompiledTestFunc   = runCompiledTest
	runGroupFunc          = runGroup
	statFileFunc          = os.Stat
)

// LinePos identifies a line in a coverage profile path (such as a mutant's
// CoverageFile). Comparable so it keys maps directly with zero allocations.
type LinePos struct {
	File string
	Line int
}

// Package is a package in the coverage map's scope that has tests.
type Package struct {
	ImportPath string
	Dir        string
}

// TestRef identifies a single test by its package import path and function name.
type TestRef struct {
	Pkg  string
	Name string
}

// TestMap maps source positions to the test functions that cover them, along
// with per-test durations and package-suite metadata.
//
// Concurrency: BuildTestMap finishes all writes before returning; TestMap is
// strictly immutable thereafter so runner workers read it concurrently without
// locking.
type TestMap struct {
	index       map[LinePos]map[TestRef]bool
	durations   map[TestRef]time.Duration
	suites      []Package
	crossPkg    bool
	testDeps    map[string]map[string]bool
	testArgs    []string
	hasTestArgs bool
	warnings    []string
}

func newTestMap(crossPkg bool) *TestMap {
	return &TestMap{
		index:     make(map[LinePos]map[TestRef]bool),
		durations: make(map[TestRef]time.Duration),
		crossPkg:  crossPkg,
	}
}

// SuitePkgs returns the packages whose whole test suites decide whether a
// mutant in pkg lives, sorted by import path. Without -coverpkg that is pkg
// itself when it has tests; with it, every package whose test binary links pkg.
func (tm *TestMap) SuitePkgs(pkg string) []Package {
	if tm == nil {
		return nil
	}
	var pkgs []Package
	for _, p := range tm.suites {
		if p.ImportPath == pkg || tm.crossPkg && tm.links(p.ImportPath, pkg) {
			pkgs = append(pkgs, p)
		}
	}
	return pkgs
}

// Suites returns a copy of every package in the map's scope that has tests,
// sorted by import path.
func (tm *TestMap) Suites() []Package {
	if tm == nil {
		return nil
	}
	return slices.Clone(tm.suites)
}

// SuiteDir returns the directory of pkg if it is one of the map's suites.
func (tm *TestMap) SuiteDir(pkg string) (string, bool) {
	if tm == nil {
		return "", false
	}
	i, ok := slices.BinarySearchFunc(tm.suites, pkg, func(p Package, pkg string) int {
		return strings.Compare(p.ImportPath, pkg)
	})
	if !ok {
		return "", false
	}
	return tm.suites[i].Dir, true
}

// Warnings returns non-fatal problems encountered while building the map.
func (tm *TestMap) Warnings() []string {
	return tm.warnings
}

// TestArgs returns the resolved test-binary arguments computed during
// BuildTestMap, if any were resolved, so callers can reuse them without
// running `go test -n` a second time.
func (tm *TestMap) TestArgs() ([]string, bool) {
	if tm == nil || !tm.hasTestArgs {
		return nil, false
	}
	return slices.Clone(tm.testArgs), true
}

// links reports whether p's test binary links pkg, conservatively returning
// true when p's links are unknown.
func (tm *TestMap) links(p, pkg string) bool {
	deps, known := tm.testDeps[p]
	return !known || deps[pkg]
}

// TestRefsFor returns the tests covering (file, line), or nil if unmapped.
func (tm *TestMap) TestRefsFor(file string, line int) []TestRef {
	if tm == nil {
		return nil
	}
	return slices.Collect(maps.Keys(tm.index[LinePos{File: file, Line: line}]))
}

// SumDurationsForRefs sums the recorded wall-time of refs and reports whether
// every ref had a recorded timing. Empty input or any missing timing returns
// (0, false) so callers fall back to the global ceiling.
func (tm *TestMap) SumDurationsForRefs(refs []TestRef) (time.Duration, bool) {
	if tm == nil || len(refs) == 0 {
		return 0, false
	}
	var total time.Duration
	for _, r := range refs {
		d, ok := tm.durations[r]
		if !ok {
			return 0, false
		}
		total += d
	}
	return total, true
}

// TestMapFixture holds raw TestMap fields for tests outside package coverage
// so they can construct hand-built maps without spinning up `go test`.
type TestMapFixture struct {
	Durations map[TestRef]time.Duration
	Index     map[LinePos][]TestRef
	Suites    []Package
	CrossPkg  bool
	TestDeps  map[string]map[string]bool
	Warnings  []string
}

// NewTestMapForTesting constructs a TestMap from f. Production code must use
// BuildTestMap.
func NewTestMapForTesting(f TestMapFixture) *TestMap {
	tm := newTestMap(f.CrossPkg)
	for k, d := range f.Durations {
		if d > 0 {
			tm.durations[k] = d
		}
	}
	for pos, refs := range f.Index {
		set := make(map[TestRef]bool, len(refs))
		for _, r := range refs {
			set[r] = true
		}
		tm.index[pos] = set
	}
	tm.suites = slices.SortedFunc(slices.Values(f.Suites), func(a, b Package) int {
		return strings.Compare(a.ImportPath, b.ImportPath)
	})
	tm.testDeps = f.TestDeps
	tm.warnings = f.Warnings
	return tm
}

// compiledPkg holds a pre-compiled test binary for a package.
type compiledPkg struct {
	Package
	binPath  string
	testArgs []string
	goroot   string
}

// pkgFailure pairs a package with a compile or listing error.
type pkgFailure struct {
	pkg Package
	err error
}

// BuildOptions configures BuildTestMap.
type BuildOptions struct {
	CoverPkg    string
	Tags        string
	TmpDir      string
	Workers     int
	TestTimeout time.Duration
	TestFlags   []string
	Lines       map[LinePos]bool
	GOROOT      string
}

// BuildTestMap compiles each package's test binary once, lists the tests each
// binary contains, runs every test function alone with coverage, and verifies
// multi-test groups pass together.
func BuildTestMap(ctx context.Context, projectDir string, packages []string, opts BuildOptions) (*TestMap, error) {
	// 1. Resolve packages and compile test binaries.
	resolvedPkgs, err := resolvePackagesFunc(ctx, projectDir, packages, opts.Tags)
	if err != nil {
		return nil, fmt.Errorf("resolving packages: %w", err)
	}

	pkgBins, compileFailures := buildPkgBins(ctx, projectDir, opts, resolvedPkgs)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tm := newTestMap(opts.CoverPkg != "")
	tm.suites = suitePkgs(pkgBins, compileFailures)
	if len(pkgBins) == 0 && len(compileFailures) > 0 {
		return tm.unrouted(fmt.Errorf("no test binary compiled (%d packages failed); first failure: %w",
			len(compileFailures), compileFailures[0].err))
	}
	if err := tm.setTestArgs(ctx, projectDir, opts, pkgBins); err != nil {
		return tm.unrouted(err)
	}

	// 2. List each binary's tests.
	tests, listFailures := listTestsFunc(ctx, pkgBins, opts.TestTimeout, opts.Workers)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(tests) == 0 && len(listFailures) > 0 {
		return tm.unrouted(fmt.Errorf("no tests listed (%d packages failed); first failure: %w",
			len(listFailures), listFailures[0]))
	}
	if len(listFailures) > 0 {
		tm.warnings = append(tm.warnings, fmt.Sprintf(
			"listing the tests of %d packages failed, so their mutants run their whole suites; first failure: %v",
			len(listFailures), listFailures[0]))
	}

	// 3. Run every listed test alone in parallel and index coverage + timings.
	tm.runSoloTests(ctx, tests, pkgBins, opts)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 4. Verify each multi-test group passes together without any mutant.
	failed := checkGroups(ctx, tm.testGroups(opts.Lines), pkgBins, opts.TestTimeout, opts.Workers)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(failed) > 0 {
		tm.dropGroups(failed)
		tm.warnings = append(tm.warnings, fmt.Sprintf(
			"test groups that fail when run together without any mutant: %d, so mutants on their lines run whole suites instead; first: %s",
			len(failed), failed[0]))
	}

	// 5. Under -coverpkg, resolve which packages each suite's test binary links.
	if tm.crossPkg {
		paths := make([]string, len(tm.suites))
		for i, p := range tm.suites {
			paths[i] = p.ImportPath
		}
		if tm.testDeps, err = testDepsFunc(ctx, projectDir, opts, paths); err != nil {
			tm.warnings = append(tm.warnings, fmt.Sprintf(
				"reading what each package's tests link failed, so every survivor is re-checked against every package's suite: %v", err))
		}
	}
	return tm, nil
}

// unrouted handles a build that can route no mutants: drops the map when
// single-package, or keeps suites and records err as a warning under -coverpkg.
func (tm *TestMap) unrouted(err error) (*TestMap, error) {
	if !tm.crossPkg {
		return nil, err
	}
	tm.warnings = append(tm.warnings, fmt.Sprintf(
		"routing mutants to their covering tests failed, so each runs its own package's whole suite and every survivor is re-checked against every package's suite: %v", err))
	return tm, nil
}

// suitePkgs returns all packages with tests (compiled or failed), sorted by
// import path.
func suitePkgs(pkgBins map[string]*compiledPkg, failures []pkgFailure) []Package {
	pkgs := make([]Package, 0, len(pkgBins)+len(failures))
	for _, cp := range pkgBins {
		pkgs = append(pkgs, cp.Package)
	}
	for _, f := range failures {
		pkgs = append(pkgs, f.pkg)
	}
	slices.SortFunc(pkgs, func(a, b Package) int { return strings.Compare(a.ImportPath, b.ImportPath) })
	return pkgs
}

// runParallel fans items out across bounded worker goroutines, passing each
// worker's stable 0..N-1 ID and item to fn until items are drained or ctx ends.
func runParallel[T any](ctx context.Context, workers int, items []T, fn func(workerID int, item T)) {
	work := make(chan T, len(items))
	for _, item := range items {
		work <- item
	}
	close(work)
	// gomutants:disable-next-line INTEGER_INCREMENT reason="raising the floor from 1 to 2 still clamps to a valid worker count >=1"
	n := min(max(1, workers), len(items))
	var wg sync.WaitGroup
	for id := range n {
		wg.Go(func() {
			for item := range work {
				if ctx.Err() != nil {
					return
				}
				fn(id, item)
			}
		})
	}
	wg.Wait()
}

// runSoloTests runs each test alone in parallel against its compiled binary,
// indexing its covered lines and duration into tm. Once a test in a package
// times out alone, remaining tests in that package are skipped.
func (tm *TestMap) runSoloTests(ctx context.Context, tests []TestRef, pkgBins map[string]*compiledPkg, opts BuildOptions) {
	var (
		mu      sync.Mutex
		stalled = map[string]bool{}
	)
	runParallel(ctx, opts.Workers, tests, func(workerID int, test TestRef) {
		cp := pkgBins[test.Pkg]
		if cp == nil {
			return
		}
		mu.Lock()
		isStalled := stalled[test.Pkg]
		mu.Unlock()
		if isStalled {
			return
		}
		profilePath := filepath.Join(opts.TmpDir, fmt.Sprintf("testmap-%d.cov", workerID))
		blocks, dur, err := runCompiledTestFunc(ctx, cp, test.Name, profilePath, opts.TestTimeout)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			if errors.Is(err, errSoloTimeout) {
				stalled[test.Pkg] = true
			}
			return
		}
		tm.addBlocks(test, blocks)
		if dur > 0 {
			tm.durations[test] += dur
		}
	})
}

// addBlocks indexes a test's covered blocks into tm.index.
func (tm *TestMap) addBlocks(test TestRef, blocks []Block) {
	for _, b := range blocks {
		if b.Count == 0 {
			continue
		}
		for line := b.StartLine; line <= b.EndLine; line++ {
			pos := LinePos{File: b.File, Line: line}
			if tm.index[pos] == nil {
				tm.index[pos] = make(map[TestRef]bool)
			}
			tm.index[pos][test] = true
		}
	}
}

// testGroup is the sorted set of tests in one package that cover a line.
type testGroup struct {
	pkg   string
	tests []string
}

func (g testGroup) key() string {
	return g.pkg + "\x00" + strings.Join(g.tests, "\x00")
}

func (g testGroup) String() string {
	return g.pkg + ": " + strings.Join(g.tests, ", ")
}

func compareGroups(a, b testGroup) int {
	if c := strings.Compare(a.pkg, b.pkg); c != 0 {
		return c
	}
	return slices.Compare(a.tests, b.tests)
}

func lineGroups(set map[TestRef]bool) []testGroup {
	byPkg := map[string][]string{}
	for k := range set {
		byPkg[k.Pkg] = append(byPkg[k.Pkg], k.Name)
	}
	var groups []testGroup
	for pkg, tests := range byPkg {
		slices.Sort(tests)
		groups = append(groups, testGroup{pkg: pkg, tests: tests})
	}
	return groups
}

// testGroups returns distinct groups of 2+ tests covering lines (all lines
// when lines is nil), sorted.
func (tm *TestMap) testGroups(lines map[LinePos]bool) []testGroup {
	keys := maps.Keys(tm.index)
	if lines != nil {
		keys = maps.Keys(lines)
	}
	seen := map[string]bool{}
	var groups []testGroup
	for pos := range keys {
		for _, g := range lineGroups(tm.index[pos]) {
			if len(g.tests) > 1 && !seen[g.key()] {
				seen[g.key()] = true
				groups = append(groups, g)
			}
		}
	}
	slices.SortFunc(groups, compareGroups)
	return groups
}

// dropGroups removes failed groups from lines whose tests in that package
// match the group exactly.
func (tm *TestMap) dropGroups(failed []testGroup) {
	drop := make(map[string]bool, len(failed))
	for _, g := range failed {
		drop[g.key()] = true
	}
	for pos, set := range tm.index {
		for _, g := range lineGroups(set) {
			if !drop[g.key()] {
				continue
			}
			for _, name := range g.tests {
				delete(set, TestRef{Pkg: g.pkg, Name: name})
			}
		}
		if len(set) == 0 {
			delete(tm.index, pos)
		}
	}
}

type groupResult int

const (
	groupPassed groupResult = iota
	groupFailed
	groupOutOfPorts
)

var (
	outOfPortsErrnos = []syscall.Errno{syscall.EADDRNOTAVAIL, syscall.EAGAIN}
	outOfPortsMsgs   = func() [][]byte {
		msgs := make([][]byte, len(outOfPortsErrnos))
		for i, e := range outOfPortsErrnos {
			msgs[i] = []byte(e.Error())
		}
		return msgs
	}()
	// groupRetryWaits are the pauses before each re-run of groups that ran out
	// of ports, halving concurrency each round to let TIME_WAIT drain.
	groupRetryWaits = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}
)

// checkGroups runs each group against its compiled binary across workers
// goroutines, retrying out-of-ports failures with backoff and halved
// concurrency, and returns failed groups sorted.
func checkGroups(ctx context.Context, groups []testGroup, pkgBins map[string]*compiledPkg, timeout time.Duration, workers int) []testGroup {
	var failed []testGroup
	for round := 0; ; round++ {
		var (
			mu          sync.Mutex
			roundFailed []testGroup
			outOfPorts  []testGroup
		)
		runParallel(ctx, workers, groups, func(_ int, g testGroup) {
			result := runGroupFunc(ctx, pkgBins[g.pkg], g.tests, timeout)
			mu.Lock()
			defer mu.Unlock()
			switch result {
			case groupFailed:
				roundFailed = append(roundFailed, g)
			case groupOutOfPorts:
				outOfPorts = append(outOfPorts, g)
			}
		})
		failed = append(failed, roundFailed...)
		if len(outOfPorts) == 0 || round == len(groupRetryWaits) || !waitRetry(ctx, groupRetryWaits[round]) {
			failed = append(failed, outOfPorts...)
			break
		}
		groups, workers = outOfPorts, workers/2
	}
	slices.SortFunc(failed, compareGroups)
	return failed
}

func waitRetry(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	select {
	case <-ctx.Done():
		// gomutants:disable-next-line STATEMENT_REMOVE reason="timer cleanup only; Go 1.23+ GC collects unreferenced timers"
		t.Stop()
		return false
	case <-t.C:
		return true
	}
}

// runGroup runs tests together against cp's binary within timeout.
func runGroup(ctx context.Context, cp *compiledPkg, tests []string, timeout time.Duration) groupResult {
	ctx, cancel := withTestTimeout(ctx, timeout)
	defer cancel()
	args := append([]string{"-test.run=" + gotest.RunPattern(tests)}, cp.testArgs...)
	cmd := testBinaryCmd(ctx, cp, args)
	out := &outOfPortsWriter{}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	switch {
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		// gomutants:disable-next-line RETURN_ZERO reason="groupPassed is groupResult's zero value, so returning the zero value is observably identical"
		return groupPassed
	case out.seen:
		return groupOutOfPorts
	}
	return groupFailed
}

// outOfPortsWriter discards output while scanning for outOfPortsMsgs across
// arbitrary Write boundaries, short-circuiting once matched.
type outOfPortsWriter struct {
	tail []byte
	seen bool
}

func (w *outOfPortsWriter) Write(p []byte) (int, error) {
	if w.seen {
		return len(p), nil
	}
	buf := append(w.tail, p...)
	var longest int
	for _, msg := range outOfPortsMsgs {
		if bytes.Contains(buf, msg) {
			w.seen = true
			w.tail = nil
			return len(p), nil
		}
		longest = max(longest, len(msg))
	}
	w.tail = append(w.tail[:0], buf[len(buf)-min(len(buf), longest):]...)
	return len(p), nil
}

// buildPkgBins compiles each package's test binary, skipping packages with no
// test files and returning any compile failures.
func buildPkgBins(ctx context.Context, projectDir string, opts BuildOptions, pkgs []Package) (map[string]*compiledPkg, []pkgFailure) {
	pkgBins := make(map[string]*compiledPkg)
	var failures []pkgFailure
	for _, pkg := range pkgs {
		cp, err := compileTestBinaryFunc(ctx, projectDir, opts, pkg)
		if err != nil {
			if !errors.Is(err, errNoTestBinary) {
				failures = append(failures, pkgFailure{pkg: pkg, err: err})
			}
			continue
		}
		pkgBins[pkg.ImportPath] = cp
	}
	return pkgBins, failures
}

var (
	errNoTestBinary = errors.New("no test files")
	errSoloTimeout  = errors.New("timed out when run alone")
)

// compileTestBinary builds pkg's coverage-instrumented test binary into a
// unique subdirectory of opts.TmpDir.
func compileTestBinary(ctx context.Context, projectDir string, opts BuildOptions, pkg Package) (*compiledPkg, error) {
	binDir, err := os.MkdirTemp(opts.TmpDir, "testbin-")
	if err != nil {
		return nil, fmt.Errorf("go test -c %s: %w", pkg.ImportPath, err)
	}
	binPath := filepath.Join(binDir, path.Base(pkg.ImportPath)+".test")
	args := []string{"test", "-c", "-o", binPath, "-cover"}
	if opts.CoverPkg != "" {
		args = append(args, "-coverpkg="+opts.CoverPkg)
	}
	if opts.Tags != "" {
		args = append(args, tagsBuildFlag+opts.Tags)
	}
	args = append(args, pkg.ImportPath)
	args = append(args, gotest.BuildFlags(opts.TestFlags)...)

	cmd := goCmd(ctx, projectDir, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go test -c %s: %w\n%s", pkg.ImportPath, err, stderr.String())
	}
	if _, err := statFileFunc(binPath); err != nil {
		return nil, fmt.Errorf("test binary missing for %s: %w: %w", pkg.ImportPath, errNoTestBinary, err)
	}
	return &compiledPkg{
		Package: pkg,
		binPath: binPath,
		goroot:  opts.GOROOT,
	}, nil
}

// runCompiledTest runs a single test against cp's binary, writing coverage to
// profilePath and returning covered blocks and wall-clock duration.
func runCompiledTest(ctx context.Context, cp *compiledPkg, testName, profilePath string, timeout time.Duration) (blocks []Block, dur time.Duration, err error) {
	args := append([]string{
		fmt.Sprintf("-test.run=^%s$", regexp.QuoteMeta(testName)),
		"-test.coverprofile=" + profilePath,
	}, cp.testArgs...)
	_ = os.Remove(profilePath)

	runCtx, cancel := withTestTimeout(ctx, timeout)
	defer cancel()
	cmd := testBinaryCmd(runCtx, cp, args)

	start := time.Now()
	runErr := cmd.Run()
	dur = time.Since(start)

	if runErr != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			return nil, dur, fmt.Errorf("%s: %w after %s", testName, errSoloTimeout, timeout)
		}
		return nil, dur, fmt.Errorf("%s failed when run alone: %w", testName, runErr)
	}

	profile, err := parseFileFunc(profilePath)
	if err != nil {
		return nil, dur, fmt.Errorf("%s: reading its coverage profile: %w", testName, err)
	}
	return profile.allBlocks(), dur, nil
}

func withTestTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return ctx, func() {
			// No timer was allocated, so cancellation is a no-op.
		}
	}
	return context.WithTimeout(ctx, timeout)
}

func testBinaryCmd(ctx context.Context, cp *compiledPkg, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, cp.binPath, args...)
	cmd.Dir = cp.Dir
	cmd.Env = gotest.BinaryEnv(cp.Dir, cp.goroot)
	proctree.Bound(cmd)
	return cmd
}

// listTests lists runnable tests in every compiled binary in parallel,
// returning failures sorted by import path.
func listTests(ctx context.Context, pkgBins map[string]*compiledPkg, timeout time.Duration, workers int) ([]TestRef, []error) {
	var (
		mu       sync.Mutex
		tests    []TestRef
		failures []pkgFailure
	)
	runParallel(ctx, workers, slices.Collect(maps.Values(pkgBins)), func(_ int, cp *compiledPkg) {
		names, err := listBinTestsFunc(ctx, cp, timeout)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			failures = append(failures, pkgFailure{pkg: cp.Package, err: err})
		}
		for _, name := range names {
			tests = append(tests, TestRef{Pkg: cp.ImportPath, Name: name})
		}
	})
	slices.SortFunc(failures, func(a, b pkgFailure) int { return strings.Compare(a.pkg.ImportPath, b.pkg.ImportPath) })
	errs := make([]error, len(failures))
	for i, f := range failures {
		errs[i] = fmt.Errorf("%s: %w", f.pkg.ImportPath, f.err)
	}
	return tests, errs
}

func listBinTests(ctx context.Context, cp *compiledPkg, timeout time.Duration) ([]string, error) {
	ctx, cancel := withTestTimeout(ctx, timeout)
	defer cancel()
	cmd := testBinaryCmd(ctx, cp, append([]string{"-test.list=."}, cp.testArgs...))

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("listing its tests timed out after %s", timeout)
		}
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("listing its tests failed: %w: %s", err, first)
	}
	return parseTestList(stdout.String()), nil
}

var runnableTestName = regexp.MustCompile(`^(Test|Fuzz|Example)[\p{L}\p{N}_]*$`)

func parseTestList(out string) []string {
	var names []string
	for line := range strings.Lines(out) {
		if name := strings.TrimSpace(line); runnableTestName.MatchString(name) {
			names = append(names, name)
		}
	}
	return names
}

// setTestArgs resolves test-binary arguments for opts.TestFlags once, attaches
// them to every compiled binary, and saves them on tm for runner reuse.
func (tm *TestMap) setTestArgs(ctx context.Context, projectDir string, opts BuildOptions, pkgBins map[string]*compiledPkg) error {
	if len(pkgBins) == 0 {
		return nil
	}
	if len(opts.TestFlags) == 0 {
		tm.hasTestArgs = true
		return nil
	}
	pkg := slices.Min(slices.Collect(maps.Keys(pkgBins)))
	args, err := testBinaryArgsFunc(ctx, projectDir, opts.GOROOT, pkg, opts.Tags, opts.TestFlags)
	if err != nil {
		return fmt.Errorf("reading the test-binary arguments for --test-flags: %w", err)
	}
	for _, cp := range pkgBins {
		cp.testArgs = args
	}
	tm.testArgs = args
	tm.hasTestArgs = true
	return nil
}

// testDeps returns, for each of pkgs, the packages its test binary links.
func testDeps(ctx context.Context, projectDir string, opts BuildOptions, pkgs []string) (map[string]map[string]bool, error) {
	args := []string{"list", "-e", "-test", "-f", "{{if not (or .Error .DepsErrors)}}{{range .Deps}}{{$.ImportPath}}\t{{.}}\n{{end}}{{end}}"}
	if opts.Tags != "" {
		args = append(args, tagsBuildFlag+opts.Tags)
	}
	args = append(args, gotest.BuildFlags(opts.TestFlags)...)
	args = append(args, pkgs...)
	cmd := goCmd(ctx, projectDir, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -test: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}

	testMains := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		testMains[p+".test"] = p
	}
	deps := make(map[string]map[string]bool)
	for line := range strings.Lines(string(out)) {
		testMain, dep, _ := strings.Cut(strings.TrimSpace(line), "\t")
		pkg, ok := testMains[testMain]
		if !ok {
			continue
		}
		if deps[pkg] == nil {
			deps[pkg] = make(map[string]bool)
		}
		dep, _, _ = strings.Cut(dep, " ")
		deps[pkg][dep] = true
	}
	return deps, nil
}

func goCmd(ctx context.Context, projectDir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = projectDir
	return cmd
}

func resolvePackages(ctx context.Context, projectDir string, patterns []string, tags string) ([]Package, error) {
	args := []string{"list", "-f", "{{.ImportPath}}\t{{.Dir}}"}
	if tags != "" {
		args = append(args, tagsBuildFlag+tags)
	}
	args = append(args, patterns...)
	cmd := goCmd(ctx, projectDir, args...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list: %w\n%s", err, stderr.String())
	}

	var pkgs []Package
	scanner := bufio.NewScanner(&stdout)
	for scanner.Scan() {
		importPath, dir, _ := strings.Cut(scanner.Text(), "\t")
		pkgs = append(pkgs, Package{ImportPath: importPath, Dir: dir})
	}
	return pkgs, nil
}
