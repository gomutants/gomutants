package runner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/proctree"
)

// ResultCallback is called for each completed mutant.
type ResultCallback func(m mutator.Mutant)

// ExecOpts bundles the inner `go test` knobs forwarded to each worker:
// TestCPU (0 omits -cpu), Tags (empty omits -tags), TestFlags (user-supplied
// flags appended verbatim), GOROOT (prepended to PATH for test binaries),
// MemoryCap (per-command RSS cap in bytes; 0 defaults to config.DefaultMemoryCap,
// config.NoMemoryCap disables it), and Short (adds -short ahead of TestFlags).
type ExecOpts struct {
	TestCPU   int
	Tags      string
	TestFlags []string
	GOROOT    string
	MemoryCap int64
	Short     bool
}

// Pool coordinates parallel mutation testing.
type Pool struct {
	workers    int
	exec       ExecOpts
	policy     TimeoutPolicy
	tmpDir     string
	srcCache   map[string][]byte
	projectDir string
	testMap    *coverage.TestMap
}

// childGOMAXPROCSFor returns the GOMAXPROCS cap for each child `go test`
// when running with the given outer worker count (0 = inherit for 1 worker).
func childGOMAXPROCSFor(workers int) int {
	if workers <= 1 {
		return 0
	}
	return max(1, runtime.NumCPU()/workers)
}

// NewPool creates a worker pool. Short is automatically enabled when
// GOMUTANTS_TEST_SHORT=1 is set in the environment.
func NewPool(workers int, exec ExecOpts, policy TimeoutPolicy, tmpDir string, srcCache map[string][]byte, projectDir string, testMap *coverage.TestMap) *Pool {
	exec.Short = exec.Short || ShortFlagFromEnv()
	return &Pool{
		workers:    workers,
		exec:       exec,
		policy:     policy,
		tmpDir:     tmpDir,
		srcCache:   srcCache,
		projectDir: projectDir,
		testMap:    testMap,
	}
}

// Run tests all pending mutants in parallel, updating mutants in place and
// calling onResult serially for each completion (safe for non-concurrent
// checkpoint readers scanning mutants).
func (p *Pool) Run(ctx context.Context, mutants []mutator.Mutant, onResult ResultCallback) {
	var pending []int
	for i, m := range mutants {
		if m.Status == mutator.StatusPending {
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return
	}

	// Group by (Pkg, File, StartOffset) so consecutive mutants share the Go
	// build cache for dependencies and stdlib.
	slices.SortStableFunc(pending, func(a, b int) int {
		return mutator.CompareMutant(mutants[a], mutants[b])
	})

	workers := p.createWorkers(newRSSMonitor())
	if len(workers) == 0 {
		fmt.Fprintln(os.Stderr, "gomutants: no workers could be started; no mutant could be tested")
		failPending(mutants, pending, onResult)
		return
	}

	work := make(chan int, len(pending))
	for _, idx := range pending {
		work <- idx
	}
	close(work)

	var (
		outMu sync.Mutex
		wg    sync.WaitGroup
	)
	for _, w := range workers {
		wg.Go(func() {
			for idx := range work {
				if ctx.Err() != nil {
					return
				}
				result := w.Test(ctx, mutants[idx])
				outMu.Lock()
				mutants[idx] = result
				if onResult != nil {
					onResult(result)
				}
				outMu.Unlock()
			}
		})
	}
	wg.Wait()
}

// failPending marks every pending mutant as StatusInfraError when no workers
// could be created, so they are reported rather than silently vanishing.
func failPending(mutants []mutator.Mutant, pending []int, onResult ResultCallback) {
	for _, idx := range pending {
		mutants[idx].Status = mutator.StatusInfraError
		if onResult != nil {
			onResult(mutants[idx])
		}
	}
}

// createWorkers builds up to p.workers workers sharing one binArgsCache,
// suiteCaps, and rssMonitor. When p.testMap already resolved test-binary
// arguments, binArgsCache is pre-seeded to avoid a redundant `go test -n`.
func (p *Pool) createWorkers(mon *rssMonitor) []*Worker {
	workers := make([]*Worker, 0, p.workers)
	gomax := childGOMAXPROCSFor(p.workers)
	binArgs := &binArgsCache{}
	if args, ok := p.testMap.TestArgs(); ok {
		binArgs.args = append([]string{"-test.paniconexit0", "-test.failfast=true"}, args...)
		binArgs.read = true
	}
	caps := &suiteCaps{}
	for i := range p.workers {
		w, err := newWorkerFunc(i, p.exec, p.tmpDir, p.policy, p.srcCache, p.projectDir, p.testMap)
		if err != nil {
			fmt.Fprintf(os.Stderr, "gomutants: NewWorker %d failed: %v\n", i, err)
			continue
		}
		w.childGOMAXPROCS = gomax
		w.binArgs = binArgs
		w.suiteCaps = caps
		w.rss = mon
		workers = append(workers, w)
	}
	return workers
}

// newWorkerFunc is the constructor used by createWorkers; swappable for tests.
var newWorkerFunc = NewWorker

// headTailBuffer retains the first limit bytes and last limit bytes written to
// it, replacing any middle bytes with an omission marker. Used by
// MeasureBaseline so verbose passing output cannot balloon memory or push a
// failing test's report off the end of the capture. Not safe for concurrent
// writes; MeasureBaseline relies on os/exec sharing one pipe when Stdout and
// Stderr point to the same *headTailBuffer.
type headTailBuffer struct {
	limit   int
	head    []byte
	tail    []byte
	tailPos int // next overwrite index in tail once len(tail) == limit
	omitted int
}

func (b *headTailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	take := min(len(p), b.limit-len(b.head))
	b.head = append(b.head, p[:take]...)
	p = p[take:]

	fill := min(len(p), b.limit-len(b.tail))
	b.tail = append(b.tail, p[:fill]...)
	p = p[fill:]
	if len(p) == 0 {
		return n, nil
	}

	b.omitted += len(p)
	p = p[max(0, len(p)-b.limit):]
	first := copy(b.tail[b.tailPos:], p)
	copy(b.tail, p[first:])
	b.tailPos = (b.tailPos + len(p)) % b.limit
	return n, nil
}

func (b *headTailBuffer) String() string {
	if b.omitted == 0 {
		return string(b.head) + string(b.tail)
	}
	return fmt.Sprintf("%s\n[... %d bytes of output omitted ...]\n%s%s",
		b.head, b.omitted, b.tail[b.tailPos:], b.tail[:b.tailPos])
}

// MeasureBaseline runs the test suite once to determine baseline duration.
// testFlags land after packages so unrecognized test-binary flags don't demote
// package names to positional arguments (issue #75).
func MeasureBaseline(ctx context.Context, projectDir string, packages []string, tags string, testFlags []string) (time.Duration, error) {
	args := []string{"test", "-count=1"}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(args, packages...)
	args = append(args, testFlags...)
	cmd := execCommandContext(ctx, "go", args...)
	cmd.Dir = projectDir
	proctree.Bound(cmd)

	output := &headTailBuffer{limit: maxCapturedOutput}
	cmd.Stdout = output
	cmd.Stderr = output

	start := time.Now()
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("baseline test failed: %w\n%s", err, output.String())
	}
	return time.Since(start), nil
}

// RunCoverage runs `go test -coverprofile` and returns the profile path.
// testFlags land after packages (issue #75).
func RunCoverage(ctx context.Context, projectDir string, packages []string, coverPkg, tags string, tmpDir string, testFlags []string) (string, error) {
	profilePath := filepath.Join(tmpDir, "coverage.out")

	args := []string{"test", "-count=1", "-coverprofile=" + profilePath}
	if coverPkg != "" {
		args = append(args, "-coverpkg="+coverPkg)
	}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(args, packages...)
	args = append(args, testFlags...)

	cmd := execCommandContext(ctx, "go", args...)
	cmd.Dir = projectDir
	proctree.Bound(cmd)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = os.Stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("coverage run failed: %w\n%s", err, stderr.String())
	}
	return profilePath, nil
}
