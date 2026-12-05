package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/gotest"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/patch"
	"github.com/gomutants/gomutants/internal/proctree"
)

// suiteRSSCeilingFactor bounds an unmutated suite measurement and its raised
// memory cap at this multiple of the worker's base memory cap (issue #124).
const suiteRSSCeilingFactor = 4

// maxCapturedOutput caps per-stream subprocess capture so a chatty or
// panic-looping mutant cannot balloon gomutants' own RSS.
const maxCapturedOutput = 1 << 20 // 1 MiB

// Package-level knobs and test indirections.
var (
	monitorPollInterval = 1 * time.Second
	buildTimeout        = 10 * time.Minute
	writeFileFunc       = os.WriteFile
	writeOverlayFunc    = patch.WriteOverlay
	execCommandContext  = exec.CommandContext
	startCommandFunc    = func(cmd *exec.Cmd) error { return cmd.Start() }
	testBinaryArgsFunc  = gotest.BinaryArgs
)

// ShortFlagFromEnv reports whether inner `go test` runs should pass -short.
func ShortFlagFromEnv() bool {
	return os.Getenv("GOMUTANTS_TEST_SHORT") == "1"
}

// cappedBuffer accumulates writes up to maxCapturedOutput bytes and records
// whether any bytes were dropped (used by classifyTestOutcome).
type cappedBuffer struct {
	buf       []byte
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	take := min(len(p), max(0, maxCapturedOutput-len(c.buf)))
	c.buf = append(c.buf, p[:take]...)
	if take != len(p) {
		c.truncated = true
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return string(c.buf) }

// binArgsCache resolves and caches the test-binary arguments `go test -n`
// produces for a run's flags, shared across a pool's workers.
type binArgsCache struct {
	mu   sync.Mutex
	args []string
	read bool
}

func (c *binArgsCache) get(ctx context.Context, projectDir, goroot, pkg, tags string, flags []string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read {
		return c.args, nil
	}
	args, err := testBinaryArgsFunc(ctx, projectDir, goroot, pkg, tags, flags)
	if err != nil {
		return nil, err
	}
	c.args, c.read = args, true
	return args, nil
}

// suiteCapResult is the outcome of measuring a package's unmutated test suite
// memory usage (issue #124).
type suiteCapResult struct {
	cap         int64 // >0 when measured (at least base); 0 when failed or overCeiling
	overCeiling bool
}

type suiteCap struct {
	mu   sync.Mutex
	done bool
	res  suiteCapResult
}

// suiteCaps stores per-package raised memory caps for test runs, shared across
// a pool's workers. A package stays at base until a test run exceeds it, at
// which point its unmutated suite is measured once.
type suiteCaps struct {
	mu   sync.Mutex
	pkgs map[string]*suiteCap
}

func (c *suiteCaps) entry(pkg string) *suiteCap {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pkgs == nil {
		c.pkgs = make(map[string]*suiteCap)
	}
	e := c.pkgs[pkg]
	if e == nil {
		e = &suiteCap{}
		c.pkgs[pkg] = e
	}
	return e
}

func (c *suiteCaps) get(pkg string, base int64) int64 {
	c.mu.Lock()
	e := c.pkgs[pkg]
	c.mu.Unlock()
	if e == nil {
		return base
	}
	e.mu.Lock()
	n := e.res.cap
	e.mu.Unlock()
	if n > 0 {
		return n
	}
	return base
}

// measure runs fn once for pkg and caches the result unless ctx was cancelled
// (a cancelled run must not poison future measurements).
func (c *suiteCaps) measure(ctx context.Context, pkg string, fn func() suiteCapResult) suiteCapResult {
	e := c.entry(pkg)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.done {
		res := fn()
		if ctx.Err() != nil {
			return suiteCapResult{}
		}
		e.res = res
		e.done = true
	}
	return e.res
}

// Worker tests mutants one at a time by staging an overlay, compiling each
// relevant package's test binary, and running it under timeout and RSS caps.
type Worker struct {
	id              int
	exec            ExecOpts
	tmpSrcPath      string
	overlayPath     string
	binDir          string
	policy          TimeoutPolicy
	sourceCache     map[string][]byte
	projectDir      string
	testMap         *coverage.TestMap
	childGOMAXPROCS int

	bins      map[string]string // current mutant's built binaries by pkg ("" = no tests)
	binArgs   *binArgsCache
	suiteCaps *suiteCaps
	rss       *rssMonitor
}

// NewWorker creates a worker with stable temp file paths in tmpDir.
func NewWorker(id int, exec ExecOpts, tmpDir string, policy TimeoutPolicy, sourceCache map[string][]byte, projectDir string, testMap *coverage.TestMap) (*Worker, error) {
	tmpSrc := filepath.Join(tmpDir, fmt.Sprintf("worker-%d.go", id))
	overlayFile := filepath.Join(tmpDir, fmt.Sprintf("overlay-%d.json", id))

	if err := writeFileFunc(tmpSrc, nil, 0o644); err != nil {
		return nil, err
	}
	if err := writeFileFunc(overlayFile, nil, 0o644); err != nil {
		return nil, err
	}
	if exec.MemoryCap == 0 {
		exec.MemoryCap = config.DefaultMemoryCap
	}

	return &Worker{
		id:          id,
		exec:        exec,
		tmpSrcPath:  tmpSrc,
		overlayPath: overlayFile,
		binDir:      tmpDir,
		policy:      policy,
		sourceCache: sourceCache,
		projectDir:  projectDir,
		testMap:     testMap,
		binArgs:     &binArgsCache{},
		suiteCaps:   &suiteCaps{},
		rss:         newRSSMonitor(),
	}, nil
}

// stageMutant patches m's source and writes the worker's temp source and
// overlay files, returning StatusPending on success or the failure status.
func (w *Worker) stageMutant(m mutator.Mutant) mutator.MutantStatus {
	original, ok := w.sourceCache[m.File]
	if !ok {
		return mutator.StatusNotViable
	}
	patched, err := patch.ApplyMutant(m.File, original, m.StartOffset, m.EndOffset, m.Replacement)
	if err != nil {
		return mutator.StatusNotViable
	}
	if err := writeOverlayFunc(w.tmpSrcPath, w.overlayPath, m.File, patched); err != nil {
		return setupErrorStatus(err)
	}
	return mutator.StatusPending
}

// Test applies a mutation and runs its covering tests (plus a full-suite
// re-check on survival), returning the updated mutant.
func (w *Worker) Test(ctx context.Context, m mutator.Mutant) mutator.Mutant {
	start := time.Now()
	if status := w.stageMutant(m); status != mutator.StatusPending {
		m.Status = status
		m.Duration = max(time.Since(start), time.Nanosecond)
		return m
	}

	defer w.removeBins()
	routed := w.routeRuns(m)
	status := w.runGroups(ctx, m, routed, w.policy.For(w.testMap, m))
	rechecked := false
	if status == mutator.StatusLived {
		if pkgs := w.recheckPkgs(m, routed); len(pkgs) > 0 {
			status = w.recheck(ctx, m, pkgs)
			rechecked = true
		}
	}
	// Parent-context cancellation leaves the mutant Pending with zero Duration.
	if ctx.Err() != nil {
		return m
	}
	m.Duration = time.Since(start)
	m.Status = status
	m.Rechecked = rechecked
	return m
}

// runGroups builds and runs each pkgRun in order, returning the first
// non-Lived status or StatusLived if every package passes.
func (w *Worker) runGroups(ctx context.Context, m mutator.Mutant, runs []pkgRun, timeout time.Duration) mutator.MutantStatus {
	left := timeout
	for _, run := range runs {
		bin, status := w.buildBin(ctx, run.pkg)
		if status != mutator.StatusLived {
			return status
		}
		if bin != "" {
			r := w.runBin(ctx, m, run, bin, left)
			if r.status != mutator.StatusLived {
				return r.status
			}
			left -= r.ran
		}
	}
	return mutator.StatusLived
}

// recheck runs each package in pkgs in full, giving each its own Global
// deadline and reusing any binary already built during the routed pass.
func (w *Worker) recheck(ctx context.Context, m mutator.Mutant, pkgs []string) mutator.MutantStatus {
	for _, pkg := range pkgs {
		if status := w.runGroups(ctx, m, []pkgRun{{pkg: pkg}}, w.policy.Global); status != mutator.StatusLived {
			return status
		}
	}
	return mutator.StatusLived
}

// buildBin builds pkg's test binary with the staged overlay on first use and
// caches its path for the current mutant. A build killed by the RSS cap is
// treated directly as StatusInfraError.
func (w *Worker) buildBin(ctx context.Context, pkg string) (string, mutator.MutantStatus) {
	if bin, ok := w.bins[pkg]; ok {
		return bin, mutator.StatusLived
	}
	bin := filepath.Join(w.binDir, fmt.Sprintf("worker-%d-%d.test", w.id, len(w.bins)))
	_ = os.Remove(bin)
	buildCtx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	cmd, stdout, stderr := w.makeCmd(buildCtx, "go", w.projectDir, w.buildArgs(pkg, bin, w.overlayPath))
	res, err := w.runMonitored(cmd, w.exec.MemoryCap)
	if err != nil {
		return "", w.startFailure(err)
	}
	if res.runErr != nil {
		if buildCtx.Err() == context.DeadlineExceeded {
			fmt.Fprintf(os.Stderr, "gomutants: worker %d: building %s took over %v, treating as %s\n", w.id, pkg, buildTimeout, mutator.StatusInfraError)
			return "", mutator.StatusInfraError
		}
		if res.memKilled {
			if ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "gomutants: worker %d: building %s went over the %d MiB memory cap and was killed, treating as %s (raise --memory-cap to test its mutants)\n",
					w.id, pkg, w.exec.MemoryCap>>20, mutator.StatusInfraError)
			}
			return "", mutator.StatusInfraError
		}
		return "", classifyBuildFailure(res.runErr, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(bin); err != nil {
		bin = ""
	}
	if w.bins == nil {
		w.bins = make(map[string]string)
	}
	w.bins[pkg] = bin
	return bin, mutator.StatusLived
}

func (w *Worker) removeBins() {
	for _, bin := range w.bins {
		if bin != "" {
			_ = os.Remove(bin)
		}
	}
	w.bins = nil
}

type binRun struct {
	status    mutator.MutantStatus
	ran       time.Duration
	memKilled bool
}

func (r binRun) overCap() bool {
	return r.memKilled && r.status == mutator.StatusTimedOut
}

// runBin executes bin for run under timeout and the package's RSS cap. When a
// run exceeds the cap, the package's unmutated suite is measured once; if its
// raised cap is higher, the run is retried under the raised cap.
func (w *Worker) runBin(ctx context.Context, m mutator.Mutant, run pkgRun, bin string, timeout time.Duration) binRun {
	dir, ok := w.pkgDir(m, run.pkg)
	if !ok {
		fmt.Fprintf(os.Stderr, "gomutants: worker %d: no directory known for package %s, treating as %s\n", w.id, run.pkg, mutator.StatusInfraError)
		return binRun{status: mutator.StatusInfraError}
	}
	binArgs, err := w.binArgs.get(ctx, w.projectDir, w.exec.GOROOT, run.pkg, w.exec.Tags, w.binFlags())
	if err != nil {
		fmt.Fprintf(os.Stderr, "gomutants: worker %d: %v, treating as %s\n", w.id, err, mutator.StatusInfraError)
		return binRun{status: mutator.StatusInfraError}
	}
	rssCap := w.suiteCaps.get(run.pkg, w.exec.MemoryCap)
	r := w.runBinOnce(ctx, run, bin, dir, binArgs, timeout, rssCap)
	if r.overCap() {
		measured := w.suiteCaps.measure(ctx, run.pkg, func() suiteCapResult {
			return w.measureSuite(ctx, run.pkg, dir, binArgs)
		})
		if measured.cap == 0 {
			w.reportSuiteUnfit(ctx, run.pkg, rssCap, measured.overCeiling)
			return binRun{status: mutator.StatusInfraError}
		}
		if measured.cap > rssCap {
			rssCap = measured.cap
			r = w.runBinOnce(ctx, run, bin, dir, binArgs, timeout, rssCap)
		}
	}
	if r.overCap() && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "gomutants: worker %d: testing %s went over the %d MiB memory cap and was killed, treating as %s\n",
			w.id, run.pkg, rssCap>>20, mutator.StatusTimedOut)
	}
	return r
}

func (w *Worker) reportSuiteUnfit(ctx context.Context, pkg string, rssCap int64, overCeiling bool) {
	if ctx.Err() != nil {
		return
	}
	why := "its tests couldn't be measured without a mutant"
	if overCeiling {
		why = fmt.Sprintf("its tests go over %d MiB without a mutant", suiteRSSCeilingFactor*w.exec.MemoryCap>>20)
	}
	fmt.Fprintf(os.Stderr, "gomutants: worker %d: testing %s went over the %d MiB memory cap, and %s, treating as %s\n",
		w.id, pkg, rssCap>>20, why, mutator.StatusInfraError)
}

func (w *Worker) runBinOnce(ctx context.Context, run pkgRun, bin, dir string, binArgs []string, timeout time.Duration, rssCap int64) binRun {
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, output, _ := w.makeCmd(runCtx, bin, dir, runArgs(run.tests, binArgs))
	cmd.Stderr = output
	cmd.Env = w.binEnv(dir)
	res, err := w.runMonitored(cmd, rssCap)
	if err != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			return binRun{status: mutator.StatusTimedOut}
		}
		return binRun{status: w.startFailure(err)}
	}
	return binRun{
		status:    classifyTestOutcome(res.runErr, res.memKilled, runCtx.Err(), output.String(), output.truncated),
		ran:       time.Since(start),
		memKilled: res.memKilled,
	}
}

// measureSuite builds and runs pkg's unmutated test suite up to
// suiteRSSCeilingFactor*w.exec.MemoryCap to determine its memory cap.
func (w *Worker) measureSuite(ctx context.Context, pkg, dir string, binArgs []string) suiteCapResult {
	fail := func(why string) suiteCapResult {
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "gomutants: worker %d: can't measure the memory %s's tests use without a mutant: %s\n", w.id, pkg, why)
		}
		return suiteCapResult{}
	}
	bin := filepath.Join(w.binDir, fmt.Sprintf("worker-%d-suite.test", w.id))
	defer func() { _ = os.Remove(bin) }()

	buildCtx, cancelBuild := context.WithTimeout(ctx, buildTimeout)
	defer cancelBuild()
	buildCmd, _, buildStderr := w.makeCmd(buildCtx, "go", w.projectDir, w.buildArgs(pkg, bin, ""))
	build, err := w.runMonitored(buildCmd, w.exec.MemoryCap)
	if err != nil {
		return fail(err.Error())
	}
	if build.runErr != nil {
		why := "building it: " + build.runErr.Error()
		if out := strings.TrimSpace(buildStderr.String()); out != "" {
			why += "\n" + out
		}
		return fail(why)
	}

	runCtx, cancelRun := context.WithTimeout(ctx, w.policy.Global)
	defer cancelRun()
	cmd, _, _ := w.makeCmd(runCtx, bin, dir, runArgs(nil, binArgs))
	cmd.Env = w.binEnv(dir)
	ceiling := suiteRSSCeilingFactor * w.exec.MemoryCap
	start := time.Now()
	res, err := w.runMonitored(cmd, ceiling)
	if err != nil {
		return fail(err.Error())
	}
	if ctx.Err() != nil {
		return suiteCapResult{}
	}
	if res.memKilled {
		fmt.Fprintf(os.Stderr, "gomutants: worker %d: %s's tests go over %d MiB without a mutant; raise --memory-cap to test its mutants\n", w.id, pkg, ceiling>>20)
		return suiteCapResult{overCeiling: true}
	}
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="a run's elapsed time never lands on the threshold to the nanosecond, so > and >= can't be told apart"
	if res.peak == 0 && time.Since(start) > 2*monitorPollInterval {
		return fail("no reading of its memory came back")
	}
	if res.runErr != nil {
		how := "failed"
		if runCtx.Err() == context.DeadlineExceeded {
			how = "ran past their deadline"
		}
		fmt.Fprintf(os.Stderr, "gomutants: worker %d: %s's tests %s without a mutant, so the %d MiB they were seen to use may be less than they need\n", w.id, pkg, how, res.peak>>20)
	}
	rssCap := min(max(w.exec.MemoryCap, 2*res.peak), ceiling)
	if rssCap > w.exec.MemoryCap {
		fmt.Fprintf(os.Stderr, "gomutants: worker %d: %s's tests use %d MiB without a mutant, so their memory cap is raised to %d MiB\n", w.id, pkg, res.peak>>20, rssCap>>20)
	}
	return suiteCapResult{cap: rssCap}
}

func (w *Worker) pkgDir(m mutator.Mutant, pkg string) (string, bool) {
	if pkg == m.Pkg {
		return filepath.Dir(m.File), true
	}
	return w.testMap.SuiteDir(pkg)
}

func (w *Worker) startFailure(err error) mutator.MutantStatus {
	status := setupErrorStatus(err)
	fmt.Fprintf(os.Stderr, "gomutants: worker %d: cmd.Start failed, treating as %s: %v\n", w.id, status, err)
	return status
}

type monitored struct {
	runErr    error
	memKilled bool
	peak      int64
}

func (w *Worker) runMonitored(cmd *exec.Cmd, rssCap int64) (monitored, error) {
	if err := startCommandFunc(cmd); err != nil {
		return monitored{}, err
	}
	var h *rssHandle
	if rssCap > 0 {
		h = w.rss.watch(cmd, rssCap)
	}
	err := cmd.Wait()
	killed, peak := h.stop()
	return monitored{runErr: err, memKilled: killed, peak: peak}, nil
}

// makeCmd constructs a process-group-bounded *exec.Cmd with capped output
// buffers and optional GOMAXPROCS cap (preserving PWD=cmd.Dir).
func (w *Worker) makeCmd(ctx context.Context, name, dir string, args []string) (*exec.Cmd, *cappedBuffer, *cappedBuffer) {
	cmd := execCommandContext(ctx, name, args...)
	cmd.Dir = dir
	proctree.Bound(cmd)
	if w.childGOMAXPROCS > 0 {
		cmd.Env = append(os.Environ(), "PWD="+cmd.Dir, fmt.Sprintf("GOMAXPROCS=%d", w.childGOMAXPROCS))
	}
	stdout := &cappedBuffer{}
	stderr := &cappedBuffer{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd, stdout, stderr
}

func (w *Worker) binEnv(dir string) []string {
	env := gotest.BinaryEnv(dir, w.exec.GOROOT)
	if w.childGOMAXPROCS > 0 {
		env = append(env, fmt.Sprintf("GOMAXPROCS=%d", w.childGOMAXPROCS))
	}
	return env
}

func (w *Worker) buildArgs(pkg, bin, overlay string) []string {
	args := []string{"test", "-c", "-o", bin, "-vet=off"}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	if w.exec.Tags != "" {
		args = append(args, "-tags="+w.exec.Tags)
	}
	args = append(args, pkg)
	return append(args, gotest.BuildFlags(w.exec.TestFlags)...)
}

func (w *Worker) binFlags() []string {
	flags := []string{"-failfast"}
	if w.exec.TestCPU > 0 {
		flags = append(flags, fmt.Sprintf("-cpu=%d", w.exec.TestCPU))
	}
	if w.exec.Short {
		flags = append(flags, "-short")
	}
	return append(flags, w.exec.TestFlags...)
}

func runArgs(tests, binArgs []string) []string {
	var args []string
	if tests != nil {
		args = append(args, "-test.run="+gotest.RunPattern(tests))
	}
	return append(args, binArgs...)
}

// pkgRun is one package's part of a mutant's run (tests == nil runs all tests).
type pkgRun struct {
	pkg   string
	tests []string
}

// routeRuns returns the ordered per-package runs to execute first for m:
// covering tests grouped by package (m.Pkg first, rest sorted), or m's whole
// own package when no covering tests are mapped.
func (w *Worker) routeRuns(m mutator.Mutant) []pkgRun {
	groups := map[string][]string{}
	for _, ref := range w.testMap.TestRefsFor(m.CoverageFile, m.Line) {
		groups[ref.Pkg] = append(groups[ref.Pkg], ref.Name)
	}
	if len(groups) == 0 {
		return []pkgRun{{pkg: m.Pkg}}
	}
	runs := make([]pkgRun, 0, len(groups))
	for _, pkg := range orderPackages(groups, m.Pkg) {
		runs = append(runs, pkgRun{pkg: pkg, tests: groups[pkg]})
	}
	return runs
}

// recheckPkgs returns the ordered packages to run in full once routed passed
// (m.Pkg first, rest sorted), omitting packages routed already ran in full.
func (w *Worker) recheckPkgs(m mutator.Mutant, routed []pkgRun) []string {
	ranFull := make(map[string]bool, len(routed))
	need := make(map[string]bool)
	for _, r := range routed {
		if r.tests == nil {
			ranFull[r.pkg] = true
		} else {
			need[r.pkg] = true
		}
	}
	for _, p := range w.testMap.SuitePkgs(m.Pkg) {
		if !ranFull[p.ImportPath] {
			need[p.ImportPath] = true
		}
	}
	return orderPackages(need, m.Pkg)
}

// orderPackages returns the keys of m with ownPkg first (when present) and the
// rest sorted.
func orderPackages[V any](m map[string]V, ownPkg string) []string {
	rest := make([]string, 0, len(m))
	for pkg := range m {
		if pkg != ownPkg {
			rest = append(rest, pkg)
		}
	}
	slices.Sort(rest)
	if _, ok := m[ownPkg]; ok {
		return append([]string{ownPkg}, rest...)
	}
	return rest
}
