package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/patch"
	"github.com/gomutants/gomutants/internal/proctree"
)

// runWithDeadline runs fn in a goroutine and fails the test if it doesn't
// return within d. Catches mutations that turn the result-collection loop
// into a hang (e.g. dropping `close(results)`), classifying them as KILLED
// instead of letting them ride out the per-mutant TIMED OUT timeout.
func runWithDeadline(t *testing.T, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("deadlocked: function exceeded %s", d)
	}
}

// setupTestProject creates a minimal Go project in a temp directory.
func setupTestProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	goMod := "module testmod\n\ngo 1.26\n"
	src := "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"
	testSrc := "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n"

	for name, content := range map[string]string{
		"go.mod":      goMod,
		"add.go":      src,
		"add_test.go": testSrc,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestChildGOMAXPROCSFor covers each branch of the helper, locking down
// CONDITIONALS_BOUNDARY (`<=` ↔ `<`), CONDITIONALS_NEGATION, the BRANCH_IF
// on the early-return body, and ARITHMETIC_BASE on `NumCPU()/workers`.
func TestChildGOMAXPROCSFor(t *testing.T) {
	tests := []struct {
		workers  int
		want     int
		wantPass func(int) bool
	}{
		// workers <= 1 must return 0 (inherit). The BRANCH_IF on the early
		// return is the only thing keeping workers=0 from triggering a
		// divide-by-zero in `NumCPU/workers`.
		{0, 0, nil},
		{1, 0, nil},
	}
	for _, tt := range tests {
		got := childGOMAXPROCSFor(tt.workers)
		if got != tt.want {
			t.Errorf("childGOMAXPROCSFor(%d) = %d, want %d", tt.workers, got, tt.want)
		}
	}

	// workers >= 2: result must be in [1, NumCPU]. Mutating `<= 1` to `<= 2`
	// returns 0 for workers=2; mutating `/` to `*` blows past NumCPU.
	if got := childGOMAXPROCSFor(2); got < 1 || got > runtime.NumCPU() {
		t.Errorf("childGOMAXPROCSFor(2) = %d, must be in [1, NumCPU=%d]",
			got, runtime.NumCPU())
	}
	// When workers > NumCPU, NumCPU/workers == 0 so max(1, ...) must clamp
	// to exactly 1 (kills both 1->0 and 1->2).
	if got := childGOMAXPROCSFor(runtime.NumCPU() + 1); got != 1 {
		t.Errorf("childGOMAXPROCSFor(NumCPU+1) = %d, want 1", got)
	}
}

func TestPoolRunNoPending(t *testing.T) {
	p := NewPool(2, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, t.TempDir(), nil, ".", nil)
	mutants := []mutator.Mutant{
		{ID: 1, Status: mutator.StatusNotCovered},
		{ID: 2, Status: mutator.StatusKilled},
	}

	p.Run(context.Background(), mutants, nil)
	if len(mutants) != 2 {
		t.Fatalf("expected 2 mutants returned, got %d", len(mutants))
	}
	if mutants[0].Status != mutator.StatusNotCovered {
		t.Errorf("mutant 1 status=%v, want NOT_COVERED", mutants[0].Status)
	}
	if mutants[1].Status != mutator.StatusKilled {
		t.Errorf("mutant 2 status=%v, want KILLED", mutants[1].Status)
	}
}

// TestPoolRunNoPendingDoesNotCreateWorkers kills BRANCH_IF on the
// `if len(pending) == 0 { return mutants }` body. Without the early return,
// Run would still construct workers (NewWorker writes worker-N.go and
// overlay-N.json into tmpDir) before falling through to the empty results
// loop and producing the same final mutant slice. Asserting the tmpDir is
// untouched is the only observable handle we have on the early-return.
func TestPoolRunNoPendingDoesNotCreateWorkers(t *testing.T) {
	tmpDir := t.TempDir()
	p := NewPool(2, ExecOpts{}, TimeoutPolicy{Global: time.Second}, tmpDir, nil, ".", nil)
	mutants := []mutator.Mutant{
		{ID: 1, Status: mutator.StatusKilled},
	}
	p.Run(context.Background(), mutants, nil)
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("tmpDir has %d entries after empty-pending Run; expected 0 — early-return on len(pending)==0 was elided, workers were created", len(entries))
	}
}

// TestPoolCreateWorkersAppliesGOMAXPROCS verifies GOMAXPROCS, shared caches,
// shared rssMonitor, and pre-seeding binArgs from TestMap.TestArgs.
func TestPoolCreateWorkersAppliesGOMAXPROCS(t *testing.T) {
	p := NewPool(4, ExecOpts{}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
	mon := newRSSMonitor()
	workers := p.createWorkers(mon)
	if len(workers) == 0 {
		t.Fatal("expected workers; createWorkers returned none")
	}
	want := childGOMAXPROCSFor(4)
	for i, w := range workers {
		if w.childGOMAXPROCS != want {
			t.Errorf("worker[%d].childGOMAXPROCS = %d, want %d", i, w.childGOMAXPROCS, want)
		}
		if w.binArgs != workers[0].binArgs {
			t.Errorf("worker[%d].binArgs is not shared", i)
		}
		if w.suiteCaps != workers[0].suiteCaps {
			t.Errorf("worker[%d].suiteCaps is not shared", i)
		}
		if w.rss != mon {
			t.Errorf("worker[%d].rss is not the pool's monitor", i)
		}
	}
}

// TestPoolCreateWorkersReusesTestMapArgs verifies that when TestMap already
// resolved test-binary args, createWorkers pre-seeds binArgsCache so workers
// don't invoke `go test -n` a second time.
func TestPoolCreateWorkersReusesTestMapArgs(t *testing.T) {
	dir := setupTestProject(t)
	tm, err := coverage.BuildTestMap(context.Background(), dir, []string{"testmod"}, coverage.BuildOptions{
		TmpDir:    t.TempDir(),
		Workers:   1,
		TestFlags: []string{"-short"},
	})
	if err != nil {
		t.Fatalf("BuildTestMap: %v", err)
	}
	p := NewPool(2, ExecOpts{TestFlags: []string{"-short"}}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, dir, tm)
	workers := p.createWorkers(newRSSMonitor())
	if !workers[0].binArgs.read {
		t.Fatal("binArgsCache was not pre-seeded from TestMap.TestArgs")
	}
	if !strings.Contains(strings.Join(workers[0].binArgs.args, " "), "-test.failfast=true") ||
		!strings.Contains(strings.Join(workers[0].binArgs.args, " "), "-test.short=true") {
		t.Errorf("pre-seeded args = %q, want -test.failfast=true and -test.short=true", workers[0].binArgs.args)
	}
}

func TestPoolCreateWorkersPropagatesExecOpts(t *testing.T) {
	t.Setenv("GOMUTANTS_TEST_SHORT", "1")
	p := NewPool(2, ExecOpts{TestCPU: 3, Tags: "integration", TestFlags: []string{"-short"}, GOROOT: "/goroot", MemoryCap: 5 << 30}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
	workers := p.createWorkers(newRSSMonitor())
	if len(workers) == 0 {
		t.Fatal("expected workers; createWorkers returned none")
	}
	for i, w := range workers {
		if w.exec.TestCPU != 3 {
			t.Errorf("worker[%d].exec.TestCPU = %d, want 3", i, w.exec.TestCPU)
		}
		if w.exec.Tags != "integration" {
			t.Errorf("worker[%d].exec.Tags = %q, want integration", i, w.exec.Tags)
		}
		if w.exec.GOROOT != "/goroot" {
			t.Errorf("worker[%d].exec.GOROOT = %q, want /goroot", i, w.exec.GOROOT)
		}
		if len(w.exec.TestFlags) != 1 || w.exec.TestFlags[0] != "-short" {
			t.Errorf("worker[%d].exec.TestFlags = %v, want [-short]", i, w.exec.TestFlags)
		}
		if w.exec.MemoryCap != 5<<30 {
			t.Errorf("worker[%d].exec.MemoryCap = %d, want %d", i, w.exec.MemoryCap, int64(5<<30))
		}
		if !w.exec.Short {
			t.Errorf("worker[%d].exec.Short = false, want true from GOMUTANTS_TEST_SHORT=1", i)
		}
	}
}

func TestPoolCreateWorkersMemoryCap(t *testing.T) {
	for _, tt := range []struct {
		set, want int64
	}{
		{0, config.DefaultMemoryCap},
		{config.NoMemoryCap, config.NoMemoryCap},
	} {
		p := NewPool(1, ExecOpts{MemoryCap: tt.set}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
		workers := p.createWorkers(newRSSMonitor())
		if len(workers) != 1 || workers[0].exec.MemoryCap != tt.want {
			t.Errorf("ExecOpts.MemoryCap = %d: workers = %d, want one with MemoryCap %d", tt.set, len(workers), tt.want)
		}
	}
}

func TestPoolCreateWorkersContinuesPastFailure(t *testing.T) {
	orig := newWorkerFunc
	defer func() { newWorkerFunc = orig }()
	var calls atomic.Int32
	newWorkerFunc = func(id int, exec ExecOpts, tmpDir string, policy TimeoutPolicy, srcCache map[string][]byte, projectDir string, testMap *coverage.TestMap) (*Worker, error) {
		n := calls.Add(1)
		if n == 1 {
			return nil, errors.New("first failure")
		}
		return &Worker{id: id, exec: exec, tmpSrcPath: filepath.Join(tmpDir, "src"), overlayPath: filepath.Join(tmpDir, "ovl"), policy: policy}, nil
	}

	p := NewPool(4, ExecOpts{}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
	var workers []*Worker
	captured := captureStderr(t, func() {
		workers = p.createWorkers(newRSSMonitor())
	})
	if len(workers) != 3 {
		t.Errorf("got %d workers, want 3", len(workers))
	}
	if !strings.Contains(captured, "NewWorker 0 failed") {
		t.Errorf("stderr missing per-failure diagnostic; got: %q", captured)
	}
}

func TestPoolNoWorkersLogsToStderr(t *testing.T) {
	captured := captureStderr(t, func() {
		orig := newWorkerFunc
		defer func() { newWorkerFunc = orig }()
		newWorkerFunc = func(int, ExecOpts, string, TimeoutPolicy, map[string][]byte, string, *coverage.TestMap) (*Worker, error) {
			return nil, errors.New("always fail")
		}
		p := NewPool(2, ExecOpts{}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
		mutants := []mutator.Mutant{
			{ID: 1, File: "/abs/f.go", Pkg: "p", Status: mutator.StatusPending},
		}
		p.Run(context.Background(), mutants, nil)
	})
	if !strings.Contains(captured, "no workers could be started") {
		t.Errorf("stderr missing the diagnostic; got: %q", captured)
	}
}

func TestPoolNoWorkersMarksPendingInfra(t *testing.T) {
	orig := newWorkerFunc
	defer func() { newWorkerFunc = orig }()
	newWorkerFunc = func(int, ExecOpts, string, TimeoutPolicy, map[string][]byte, string, *coverage.TestMap) (*Worker, error) {
		return nil, errors.New("write /tmp/gomutants-0.go: no space left on device")
	}

	mutants := []mutator.Mutant{
		{ID: 1, File: "/abs/f.go", Pkg: "p", Status: mutator.StatusPending},
		{ID: 2, File: "/abs/f.go", Pkg: "p", Status: mutator.StatusPending},
		// A mutant the cache already settled must be left exactly as it is.
		{ID: 3, File: "/abs/f.go", Pkg: "p", Status: mutator.StatusKilled, FromCache: true},
	}
	var reported []mutator.Mutant
	captureStderr(t, func() {
		p := NewPool(2, ExecOpts{}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
		p.Run(context.Background(), mutants, func(m mutator.Mutant) {
			reported = append(reported, m)
		})
	})

	for _, i := range []int{0, 1} {
		if mutants[i].Status != mutator.StatusInfraError {
			t.Errorf("mutant %d = %v, want InfraError; Pending would vanish from every report bucket",
				mutants[i].ID, mutants[i].Status)
		}
	}
	if mutants[2].Status != mutator.StatusKilled {
		t.Errorf("cached mutant = %v, want its Killed verdict untouched", mutants[2].Status)
	}
	if len(reported) != 2 {
		t.Fatalf("onResult called %d times, want 2 (once per pending mutant)", len(reported))
	}
	for _, m := range reported {
		if m.Status != mutator.StatusInfraError {
			t.Errorf("reported mutant %d as %v, want InfraError", m.ID, m.Status)
		}
	}
}

// captureStderr redirects os.Stderr through a pipe for the duration of fn
// and returns whatever was written. Used to assert on log lines that have
// no other observable handle.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() { os.Stderr = orig }()

	done := make(chan struct{})
	var captured strings.Builder
	go func() {
		defer close(done)
		_, _ = io.Copy(&captured, r)
	}()
	fn()
	w.Close()
	<-done
	return captured.String()
}

// TestPoolRunWorkerCtxErrCheckHitDeterministic deterministically exercises
// the worker goroutine's `if ctx.Err() != nil { return }` body (pool.go
// lines 99–101). The pre-cancelled-ctx variant below is probabilistic on
// Linux: with ctx already cancelled when Run starts, the feeder's `select`
// between `case work <- idx:` and `case <-ctx.Done():` picks ctx.Done on
// the first iteration with probability 0.5, closing the work channel
// before any send. The worker's `for idx := range work` then exits without
// entering the body, leaving lines 99–101 uncovered on ~50% of CI runs.
//
// Strategy: feed the worker N mutants and cancel ctx synchronously inside
// the very first w.Test call (via the writeFileFunc indirection, which
// w.Test invokes before any subprocess work). When that first w.Test
// returns, ctx is already cancelled; the worker's next `for idx := range
// work` receive succeeds (the work channel was filled by the feeder before
// ctx was cancelled, since the feeder ran first), the `if ctx.Err() != nil`
// check fires true, and the early-return path is taken — no race on
// callback ordering or scheduler timing.
func TestPoolRunWorkerCtxErrCheckHitDeterministic(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}
	plusIdx := strings.IndexByte(string(src), '+')

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Hook writeFileFunc to cancel ctx during the very first w.Test call.
	// NewWorker's two preflight writes (the empty worker-N.go and
	// overlay-N.json) come first; w.Test's first write is the patched
	// source file, which is the third writeFileFunc invocation. Cancelling
	// at that point guarantees the first w.Test still completes (the
	// patched file is written before cancel takes effect on subprocess
	// start) but ctx is cancelled by the time the worker loops back to
	// `for idx := range work`, so the pre-w.Test `if ctx.Err() != nil`
	// check fires on the second iteration.
	origOverlay := writeOverlayFunc
	defer func() { writeOverlayFunc = origOverlay }()
	var overlayCalls atomic.Int32
	writeOverlayFunc = func(srcPath, overlayPath, origFile string, content []byte) error {
		if overlayCalls.Add(1) == 1 {
			cancel()
		}
		return patch.WriteOverlay(srcPath, overlayPath, origFile, content)
	}

	// Single worker so the two mutants serialize through one goroutine —
	// keeps the test's iteration-ordering guarantee tight.
	p := NewPool(1, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, t.TempDir(), cache, dir, nil)
	mk := func(id int, repl string) mutator.Mutant {
		return mutator.Mutant{
			ID: id, File: srcPath, Pkg: "testmod",
			StartOffset: plusIdx, EndOffset: plusIdx + 1,
			Replacement: repl, Status: mutator.StatusPending,
		}
	}
	mutants := []mutator.Mutant{mk(1, "-"), mk(2, "*")}

	var calls atomic.Int32
	runWithDeadline(t, 60*time.Second, func() {
		p.Run(ctx, mutants, func(mutator.Mutant) { calls.Add(1) })
	})

	// At most one result should reach the callback: the first mutant ran
	// (its writeFileFunc call cancelled ctx mid-flight, but w.Test still
	// finishes and emits a result), and the second was skipped via the
	// ctx-err early-return (its result never makes it onto the results
	// channel). BRANCH_IF on the early-return body would let the second
	// w.Test fire and bump calls to 2.
	if got := calls.Load(); got > 1 {
		t.Errorf("callback fired %d times, want at most 1 — BRANCH_IF on the worker's `if ctx.Err() != nil { return }` lets the post-cancel mutant slip through", got)
	}
}

// TestPoolRunCancelledNoCallback kills BRANCH_IF on the worker goroutine's
// `if ctx.Err() != nil { return }`. With the body elided, w.Test runs
// (returns Pending via its own ctx-cancel handling) and the result still
// makes it onto the results channel — so the user-supplied callback fires
// for a mutant the user expected to be skipped.
func TestPoolRunCancelledNoCallback(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}
	plusIdx := strings.IndexByte(string(src), '+')

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := NewPool(1, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, t.TempDir(), cache, dir, nil)
	mutants := []mutator.Mutant{
		{ID: 1, File: srcPath, Pkg: "testmod", StartOffset: plusIdx, EndOffset: plusIdx + 1, Replacement: "-", Status: mutator.StatusPending},
	}

	var calls atomic.Int32
	p.Run(ctx, mutants, func(mutator.Mutant) { calls.Add(1) })

	if got := calls.Load(); got != 0 {
		t.Errorf("callback fired %d times for cancelled ctx; BRANCH_IF on the worker's ctx.Err() check lets results through", got)
	}
}

// TestRunCoverageStdoutGoesToStderr kills STATEMENT_REMOVE on
// `cmd.Stdout = os.Stderr` in RunCoverage. `go test` buffers stdout from
// passing tests, so we make the test fail; the failure message embeds a
// unique marker that go test always prints. With the assignment in place
// the marker surfaces in the parent's stderr; without it, it disappears.
func TestRunCoverageStdoutGoesToStderr(t *testing.T) {
	const marker = "MARKER_8z2qPxV"
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tt.Fatal(\"" + marker + "\")\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	captured := captureStderr(t, func() {
		// RunCoverage returns an error because the test fails; we don't
		// care about the error itself, only the test output that should
		// have been routed to os.Stderr.
		_, _ = RunCoverage(context.Background(), dir, []string{"testmod"}, "", "", t.TempDir(), nil)
	})
	if !strings.Contains(captured, marker) {
		t.Errorf("marker %q not found in stderr capture; STATEMENT_REMOVE on `cmd.Stdout = os.Stderr` discards test output. Captured: %q", marker, captured)
	}
}

// TestPoolRunEmpty pins the early-return when no mutants are pending:
// nil input must not panic, and an all-terminal slice must not have any
// statuses overwritten by the pending-mutant pipeline.
func TestPoolRunEmpty(t *testing.T) {
	tmpDir := t.TempDir()
	p := NewPool(2, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, tmpDir, nil, ".", nil)

	// nil input — Run must early-exit cleanly.
	p.Run(context.Background(), nil, nil)

	// Non-nil but no Pending — statuses must be preserved verbatim.
	mutants := []mutator.Mutant{
		{ID: 1, Status: mutator.StatusKilled},
		{ID: 2, Status: mutator.StatusLived},
	}
	called := false
	p.Run(context.Background(), mutants, func(mutator.Mutant) { called = true })
	if mutants[0].Status != mutator.StatusKilled || mutants[1].Status != mutator.StatusLived {
		t.Errorf("statuses changed on no-pending Run: %v", mutants)
	}
	if called {
		t.Error("onResult called with no pending mutants — pending filter is wrong")
	}
}

func TestPoolRunWithPending(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}

	// Find the "+" offset.
	plusIdx := 0
	for i, c := range string(src) {
		if c == '+' && i > 30 {
			plusIdx = i
			break
		}
	}

	tmpDir := t.TempDir()
	p := NewPool(2, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, tmpDir, cache, dir, nil)

	mutants := []mutator.Mutant{
		{
			ID:          1,
			File:        srcPath,
			Pkg:         "testmod",
			StartOffset: plusIdx,
			EndOffset:   plusIdx + 1,
			Replacement: "-",
			Status:      mutator.StatusPending,
		},
		{
			ID:          2,
			File:        srcPath,
			Pkg:         "testmod",
			StartOffset: plusIdx,
			EndOffset:   plusIdx + 1,
			Replacement: "*",
			Status:      mutator.StatusPending,
		},
		{
			ID:     3,
			Status: mutator.StatusNotCovered,
		},
	}

	var callbackCount int
	runWithDeadline(t, 60*time.Second, func() {
		p.Run(context.Background(), mutants, func(m mutator.Mutant) {
			callbackCount++
		})
	})

	if len(mutants) != 3 {
		t.Fatalf("expected 3 mutants, got %d", len(mutants))
	}

	// Mutants 1 and 2 should be tested (KILLED since tests check result).
	if mutants[0].Status != mutator.StatusKilled {
		t.Errorf("mutant 1: status=%v, want KILLED", mutants[0].Status)
	}
	if mutants[1].Status != mutator.StatusKilled {
		t.Errorf("mutant 2: status=%v, want KILLED", mutants[1].Status)
	}
	// Mutant 3 unchanged.
	if mutants[2].Status != mutator.StatusNotCovered {
		t.Errorf("mutant 3: status=%v, want NOT_COVERED", mutants[2].Status)
	}
	if callbackCount != 2 {
		t.Errorf("callback called %d times, want 2", callbackCount)
	}
}

// TestPoolRunOnResultSerial pins the contract that Run invokes onResult
// from a single goroutine, serially. main.go's mid-run cache checkpointing
// hooks into this callback and reads the shared mutants slice without a
// lock — that's only sound if onResult never runs concurrently with
// itself. Multiple workers + a re-entrancy guard (a plain bool, plus a
// non-atomic counter) would trip under `-race` or fail outright if the
// pool ever dispatched results concurrently.
func TestPoolRunOnResultSerial(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}

	plusIdx := 0
	for i, c := range string(src) {
		if c == '+' && i > 30 {
			plusIdx = i
			break
		}
	}

	tmpDir := t.TempDir()
	p := NewPool(4, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, tmpDir, cache, dir, nil)

	replacements := []string{"-", "*", "/", "%"}
	mutants := make([]mutator.Mutant, len(replacements))
	for i, r := range replacements {
		mutants[i] = mutator.Mutant{
			ID:          i + 1,
			File:        srcPath,
			Pkg:         "testmod",
			StartOffset: plusIdx,
			EndOffset:   plusIdx + 1,
			Replacement: r,
			Status:      mutator.StatusPending,
		}
	}

	var inCallback bool
	var count int
	runWithDeadline(t, 90*time.Second, func() {
		p.Run(context.Background(), mutants, func(m mutator.Mutant) {
			if inCallback {
				t.Error("onResult invoked concurrently — checkpoint hook would need a lock")
			}
			inCallback = true
			count++ // non-atomic on purpose: races here are the bug we're guarding against
			inCallback = false
		})
	})

	if count != len(replacements) {
		t.Errorf("onResult called %d times, want %d", count, len(replacements))
	}
}

// TestPoolRunNoWorkersAvailable verifies that when every NewWorker call
// fails, Run surfaces the condition cleanly and does not hang on a feeder
// goroutine stuck sending into a channel that no one reads.
func TestPoolRunNoWorkersAvailable(t *testing.T) {
	// tmpDir that NewWorker can't write into — pass a path that is a
	// regular file. os.WriteFile(worker-N.go) fails with "not a directory".
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := NewPool(4, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, blocker, nil, ".", nil)
	mutants := []mutator.Mutant{
		{ID: 1, File: "/abs/f.go", Pkg: "p", Status: mutator.StatusPending},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(context.Background(), mutants, nil)
	}()
	select {
	case <-done:
		// OK — Run returned rather than deadlocking.
	case <-time.After(5 * time.Second):
		t.Fatal("Pool.Run hung when all workers failed to start")
	}
}

// TestPoolRunNonDenseIDs kills the assumption that mutant IDs are a
// dense 1-based contiguous range. With sparse IDs the old
// `mutants[result.ID-1] = result` corrupted arbitrary slots.
func TestPoolRunNonDenseIDs(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}

	plusIdx := 0
	for i, c := range string(src) {
		if c == '+' && i > 30 {
			plusIdx = i
			break
		}
	}

	p := NewPool(1, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, t.TempDir(), cache, dir, nil)
	mutants := []mutator.Mutant{
		// Sparse IDs: 100 and 500. Not 1 and 2.
		{ID: 100, File: srcPath, Pkg: "testmod",
			StartOffset: plusIdx, EndOffset: plusIdx + 1, Replacement: "-",
			Status: mutator.StatusPending},
		{ID: 500, File: srcPath, Pkg: "testmod",
			StartOffset: plusIdx, EndOffset: plusIdx + 1, Replacement: "*",
			Status: mutator.StatusPending},
	}
	p.Run(context.Background(), mutants, nil)
	if len(mutants) != 2 {
		t.Fatalf("len(mutants)=%d, want 2", len(mutants))
	}
	for _, m := range mutants {
		if m.Status == mutator.StatusPending {
			t.Errorf("mutant ID=%d still Pending — ID→index lookup failed", m.ID)
		}
	}
}

func TestPoolRunCancelled(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}

	plusIdx := 0
	for i, c := range string(src) {
		if c == '+' && i > 30 {
			plusIdx = i
			break
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately.

	p := NewPool(1, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, t.TempDir(), cache, dir, nil)

	mutants := []mutator.Mutant{
		{ID: 1, File: srcPath, Pkg: "testmod", StartOffset: plusIdx, EndOffset: plusIdx + 1, Replacement: "-", Status: mutator.StatusPending},
	}

	// Should not hang — cancelled context means workers exit early.
	p.Run(ctx, mutants, nil)
	if len(mutants) != 1 {
		t.Fatalf("expected 1 mutant, got %d", len(mutants))
	}
}

// TestPoolRunCancelledFeederExitsViaCtxDone drives the work-feeder
// goroutine's `case <-ctx.Done()` branch in Run. The work channel is
// buffered to len(pending), so sends never block — both select cases
// are ready every iteration once ctx is cancelled. With N=64 pending
// mutants and ctx pre-cancelled, Go's uniform pseudo-random select
// picks ctx.Done at least once with probability 1 - 0.5^64 (~5e-20),
// which is well below any cosmic-ray flake threshold.
func TestPoolRunCancelledFeederExitsViaCtxDone(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}
	plusIdx := strings.IndexByte(string(src), '+')

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := NewPool(1, ExecOpts{}, TimeoutPolicy{Global: 30 * time.Second}, t.TempDir(), cache, dir, nil)

	const n = 64
	mutants := make([]mutator.Mutant, n)
	for i := range mutants {
		mutants[i] = mutator.Mutant{
			ID:          i + 1,
			File:        srcPath,
			Pkg:         "testmod",
			StartOffset: plusIdx,
			EndOffset:   plusIdx + 1,
			Replacement: "-",
			Status:      mutator.StatusPending,
		}
	}

	runWithDeadline(t, 30*time.Second, func() {
		p.Run(ctx, mutants, nil)
	})
}

func TestMeasureBaseline(t *testing.T) {
	dir := setupTestProject(t)
	duration, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", nil)
	if err != nil {
		t.Fatalf("MeasureBaseline: %v", err)
	}
	if duration <= 0 {
		t.Errorf("duration=%v, want > 0", duration)
	}
}

func TestMeasureBaselineFailure(t *testing.T) {
	d, err := MeasureBaseline(context.Background(), t.TempDir(), []string{"definitely/nonexistent/pkg/zzz"}, "", nil)
	if err == nil {
		t.Fatal("expected error for nonexistent package")
	}
	if d != 0 {
		t.Errorf("expected zero duration on error, got %v", d)
	}
	// Error must include `go test` diagnostics; stderr-only coverage is pinned
	// by TestMeasureBaselineFailureShowsBuildError.
	msg := err.Error()
	if !strings.Contains(msg, "definitely/nonexistent/pkg/zzz") && !strings.Contains(msg, "no required module") && !strings.Contains(msg, "cannot find") {
		t.Errorf("error should include go test output, got: %q", msg)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("error should wrap *exec.ExitError, got: %v", err)
	}
}

// TestMeasureBaselineFailureShowsFailingTest is a regression test for issue #155.
// `go test` writes failing test reports (`--- FAIL:`, `file:line`, and failure
// messages) to stdout, so MeasureBaseline must capture stdout alongside stderr.
// Also kills STATEMENT_REMOVE on `cmd.Stdout = output`.
func TestMeasureBaselineFailureShowsFailingTest(t *testing.T) {
	dir := t.TempDir()
	failingTest := "package testmod\n\nimport \"testing\"\n\nfunc TestBrokenBaseline(t *testing.T) {\n\tt.Fatal(\"unique baseline failure detail\")\n}\n"
	for name, content := range map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": failingTest,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", nil)
	if err == nil {
		t.Fatal("expected error for failing baseline test")
	}
	if d != 0 {
		t.Errorf("expected zero duration on error, got %v", d)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("error should wrap *exec.ExitError, got: %v", err)
	}

	msg := err.Error()
	for _, want := range []string{
		"--- FAIL: TestBrokenBaseline",
		"add_test.go:",
		"unique baseline failure detail",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("baseline error missing %q; got:\n%s", want, msg)
		}
	}
}

// TestMeasureBaselineFailureShowsBuildError verifies compiler diagnostics
// written only to stderr reach the baseline error. Kills STATEMENT_REMOVE on
// `cmd.Stderr = output`.
func TestMeasureBaselineFailureShowsBuildError(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn undefinedBaselineSymbol\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", nil)
	if err == nil {
		t.Fatal("expected error for build failure")
	}
	if d != 0 {
		t.Errorf("expected zero duration on error, got %v", d)
	}
	if !strings.Contains(err.Error(), "undefinedBaselineSymbol") {
		t.Errorf("baseline error should include compiler diagnostic from stderr; got:\n%s", err)
	}
}

func TestHeadTailBuffer(t *testing.T) {
	tests := []struct {
		name   string
		limit  int
		writes []string
		want   string
	}{
		{
			name:   "empty",
			limit:  4,
			writes: nil,
			want:   "",
		},
		{
			name:   "fits in head",
			limit:  4,
			writes: []string{"ab", "c"},
			want:   "abc",
		},
		{
			name:   "exact head limit",
			limit:  4,
			writes: []string{"ab", "cd"},
			want:   "abcd",
		},
		{
			name:   "fills head and partial tail",
			limit:  4,
			writes: []string{"ab", "cde", "f"},
			want:   "abcdef",
		},
		{
			name:   "exact head plus tail limit has no omission",
			limit:  4,
			writes: []string{"abcd", "efgh"},
			want:   "abcdefgh",
		},
		{
			name:   "one byte over limit omits one byte",
			limit:  4,
			writes: []string{"abcd", "efgh", "i"},
			want:   "abcd\n[... 1 bytes of output omitted ...]\nfghi",
		},
		{
			name:   "multiple overflow writes accumulate omitted count",
			limit:  4,
			writes: []string{"ab", "cdef", "gh", "ij", "klm"},
			want:   "abcd\n[... 5 bytes of output omitted ...]\njklm",
		},
		{
			name:   "single write larger than four times limit",
			limit:  3,
			writes: []string{"0123456789abc"},
			want:   "012\n[... 7 bytes of output omitted ...]\nabc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertHeadTailBuffer(t, tt.limit, tt.writes, tt.want)
		})
	}
}

func assertHeadTailBuffer(t *testing.T, limit int, writes []string, want string) {
	t.Helper()
	b := &headTailBuffer{limit: limit}
	for _, w := range writes {
		n, err := b.Write([]byte(w))
		if err != nil {
			t.Fatalf("Write(%q) unexpected error: %v", w, err)
		}
		if n != len(w) {
			t.Fatalf("Write(%q) = %d, want %d", w, n, len(w))
		}
	}
	if got := b.String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if len(b.head) > limit {
		t.Errorf("len(head) = %d exceeds limit %d", len(b.head), limit)
	}
	if len(b.tail) > limit {
		t.Errorf("len(tail) = %d exceeds limit %d", len(b.tail), limit)
	}
}

func TestRunCoverage(t *testing.T) {
	dir := setupTestProject(t)
	tmpDir := t.TempDir()
	profilePath, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "", "", tmpDir, nil)
	if err != nil {
		t.Fatalf("RunCoverage: %v", err)
	}

	// Verify profile file was created and is non-empty.
	info, err := os.Stat(profilePath)
	if err != nil {
		t.Fatalf("profile not found: %v", err)
	}
	if info.Size() == 0 {
		t.Error("profile file is empty")
	}
}

func TestRunCoverageWithCoverpkg(t *testing.T) {
	dir := setupTestProject(t)
	tmpDir := t.TempDir()
	_, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "testmod", "", tmpDir, nil)
	if err != nil {
		t.Fatalf("RunCoverage with coverpkg: %v", err)
	}
}

func TestRunCoverageFailure(t *testing.T) {
	_, err := RunCoverage(context.Background(), t.TempDir(), []string{"definitely/nonexistent/pkg/zzz"}, "", "", t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected error for nonexistent package")
	}
	// Error must wrap stderr. Kills STATEMENT_REMOVE on `cmd.Stderr = &stderr`.
	msg := err.Error()
	if !strings.Contains(msg, "definitely/nonexistent/pkg/zzz") && !strings.Contains(msg, "no required module") && !strings.Contains(msg, "cannot find") {
		t.Errorf("error should include stderr content, got: %q", msg)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("error should wrap *exec.ExitError, got: %v", err)
	}
}

// TestRunCoverageCoverPkgApplied verifies that the -coverpkg flag is passed
// through. Kills CONDITIONALS_NEGATION, BRANCH_IF, and STATEMENT_REMOVE
// mutations on `if coverPkg != "" { args = append(args, "-coverpkg="+...) }`.
//
// Strategy: pass a coverpkg pattern that matches no package. Go still runs
// the tests successfully but records "[no statements]" — the profile file
// ends up containing only the "mode:" header. Without the flag passed
// through, the tested package's own code is instrumented and the profile
// contains block lines (e.g., "testmod/add.go:2.24,2.40 1 1").
func TestRunCoverageCoverPkgApplied(t *testing.T) {
	dir := setupTestProject(t)
	tmpDir := t.TempDir()
	profilePath, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "completely/nonexistent/zzz", "", tmpDir, nil)
	if err != nil {
		t.Fatalf("RunCoverage: %v", err)
	}
	data, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	// A profile produced with a no-match -coverpkg has only the "mode:" header.
	// Block lines (".go:") appearing means the flag was dropped by mutation.
	if strings.Contains(string(data), ".go:") {
		t.Errorf("coverpkg=nonexistent should produce empty coverage, but profile has block lines:\n%s", data)
	}
}

// setupTaggedTestProject builds a project whose only failing test sits
// behind `//go:build mytag`. The tagged test runs (and fails) only when
// `-tags=mytag` reaches the inner `go test`, making tag forwarding
// observable through pass/fail.
func setupTaggedTestProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	taggedTest := "//go:build mytag\n\npackage testmod\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {\n\tt.Fatal(\"tagged test ran\")\n}\n"
	for name, content := range map[string]string{
		"go.mod":         "module testmod\n\ngo 1.26\n",
		"add.go":         "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go":    "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
		"tagged_test.go": taggedTest,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestMeasureBaselineForwardsTags kills BRANCH_IF / CONDITIONALS_NEGATION /
// STATEMENT_REMOVE on the `if tags != "" { args = append(args, "-tags="+...) }`
// guard in MeasureBaseline: the tagged failing test compiles in only when
// the tag is forwarded, flipping the result from pass to error.
func TestMeasureBaselineForwardsTags(t *testing.T) {
	dir := setupTaggedTestProject(t)

	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", nil); err != nil {
		t.Fatalf("no tags: tagged test must be excluded, got error: %v", err)
	}
	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "mytag", nil); err == nil {
		t.Fatal("tags=mytag: tagged failing test must run and fail, but baseline succeeded")
	}
}

// setupShortSensitiveProject writes a module whose test fails only when
// `-short` is in effect. That inverted polarity is what makes forwarding
// observable: the flag reaching the inner `go test` is the difference
// between a passing and a failing run, with no timing heuristics involved.
func setupShortSensitiveProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	shortTest := "package testmod\n\nimport \"testing\"\n\nfunc TestShortSensitive(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Fatal(\"ran in short mode\")\n\t}\n}\n"
	for name, content := range map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": shortTest,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestMeasureBaselineForwardsTestFlags kills STATEMENT_REMOVE on
// `args = append(args, testFlags...)` in MeasureBaseline. The baseline must
// measure the same work the per-mutant runs do; if the flags are dropped
// here, a --test-flags=-short run is sized against a full-cost baseline.
func TestMeasureBaselineForwardsTestFlags(t *testing.T) {
	dir := setupShortSensitiveProject(t)

	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", nil); err != nil {
		t.Fatalf("no test flags: suite must pass, got error: %v", err)
	}
	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", []string{"-short"}); err == nil {
		t.Fatal("testFlags=[-short]: the short-sensitive test must run and fail, but baseline succeeded")
	}
}

// TestRunCoverageForwardsTestFlags is the RunCoverage analogue. Forwarding
// here is what keeps the profile honest: a test skipped under -short must
// not be recorded as covering, or every mutant on its lines is reported as
// a survivor rather than NOT_COVERED.
func TestRunCoverageForwardsTestFlags(t *testing.T) {
	dir := setupShortSensitiveProject(t)

	if _, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "", "", t.TempDir(), nil); err != nil {
		t.Fatalf("no test flags: suite must pass, got error: %v", err)
	}
	if _, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "", "", t.TempDir(), []string{"-short"}); err == nil {
		t.Fatal("testFlags=[-short]: the short-sensitive test must run and fail, but coverage run succeeded")
	}
}

// TestRunCoverageForwardsTags is the RunCoverage analogue of
// TestMeasureBaselineForwardsTags, pinning the same `-tags=` append guard.
func TestRunCoverageForwardsTags(t *testing.T) {
	dir := setupTaggedTestProject(t)

	if _, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "", "", t.TempDir(), nil); err != nil {
		t.Fatalf("no tags: tagged test must be excluded, got error: %v", err)
	}
	if _, err := RunCoverage(context.Background(), dir, []string{"testmod"}, "", "mytag", t.TempDir(), nil); err == nil {
		t.Fatal("tags=mytag: tagged failing test must run and fail, but coverage run succeeded")
	}
}

// setupTestBinaryFlagProject writes the layout from issue #75: a module
// root that is a valid package with *no test files*, and a `sub` package
// whose test declares a flag of its own. subFails picks whether that test
// passes or fails.
//
// The root package is the whole point. The first flag `go test` does not
// recognize marks the package list as already seen, so a package name
// after it is forwarded to the test binary as a positional argument and
// the package list falls back to `.`. A test-binary flag placed ahead of
// the package argument therefore tests `.` — and because `.` is a
// buildable package with no tests, that exits 0. No diagnostic, wrong
// package. Without the root package the same bug fails loudly ("no Go
// files in ..."), which is the variant that would have been caught
// already.
func setupTestBinaryFlagProject(t *testing.T, subFails bool) string {
	t.Helper()
	dir := t.TempDir()
	body := "if Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}"
	if subFails {
		body = "t.Fatal(\"sub test ran\")"
	}
	subTest := "package sub\n\nimport (\n\t\"flag\"\n\t\"testing\"\n)\n\n" +
		"var iterations = flag.Int(\"custom.iterations\", 100, \"a test-binary flag\")\n\n" +
		"var customShort = flag.Bool(\"short\", false, \"a flag whose name collides with go test\")\n\n" +
		"func TestAdd(t *testing.T) {\n\t_ = *iterations\n" +
		"\tif *customShort {\n\t\tt.Fatal(\"custom -short reached the test binary\")\n\t}\n\t" + body + "\n}\n"
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"go.mod":          "module testmod\n\ngo 1.26\n",
		"root.go":         "package testmod\n\nfunc Root() int {\n\treturn 1\n}\n",
		"sub/sub.go":      "package sub\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"sub/sub_test.go": subTest,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestRunCoverageProfilesTargetPackageWithTestBinaryFlags is the issue #75
// regression: `args = append(args, packages...)` must precede
// `args = append(args, testFlags...)`, or a test-binary flag swallows the
// package argument.
//
// The assertion has to be on the profile's *contents*, not on the error:
// the pre-fix run exits 0 and writes a perfectly well-formed profile — for
// the wrong package. That silence is the bug. Swapping the two appends back
// yields a profile holding root.go and no sub/sub.go, which is what every
// downstream mutant sees as NOT_COVERED.
func TestRunCoverageProfilesTargetPackageWithTestBinaryFlags(t *testing.T) {
	dir := setupTestBinaryFlagProject(t, false)

	path, err := RunCoverage(context.Background(), dir, []string{"testmod/sub"},
		"", "", t.TempDir(), []string{"-custom.iterations=5"})
	if err != nil {
		t.Fatalf("coverage run failed: %v", err)
	}
	profile, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading profile: %v", err)
	}
	if !strings.Contains(string(profile), "testmod/sub/sub.go") {
		t.Errorf("profile has no testmod/sub/sub.go — the test-binary flag swallowed "+
			"the package argument and the module root was profiled instead.\nprofile:\n%s", profile)
	}
}

// TestMeasureBaselineRunsTargetPackageWithTestBinaryFlags is the
// MeasureBaseline half of the same regression, with the inverted polarity
// setupShortSensitiveProject uses: the sub package's test fails, so an
// error proves it ran. Pre-fix this returns nil — the module root was
// tested, has no test files, and exits 0 — which is exactly the silent
// wrongness being pinned.
//
// The root-package control is what makes the error discriminating. On its
// own "baseline failed" would also be satisfied by the flag breaking the
// run outright; targeting the root with the same flag has to keep
// succeeding, so the only difference left between the two calls is which
// package the argument actually selected.
func TestMeasureBaselineRunsTargetPackageWithTestBinaryFlags(t *testing.T) {
	dir := setupTestBinaryFlagProject(t, true)
	flags := []string{"-custom.iterations=5"}

	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod"}, "", flags); err != nil {
		t.Fatalf("root package has no tests and must pass, got error: %v", err)
	}
	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod/sub"}, "", flags); err == nil {
		t.Fatal("baseline succeeded: the failing sub test never ran, so the " +
			"test-binary flag swallowed the package argument and the module root was tested")
	}
}

// TestMeasureBaselineArgsForwardsCollidingTestBinaryFlag covers why -args
// remains useful after moving user fields behind the package. The go command
// owns the unprefixed -short spelling, while a compiled test binary can
// independently register its own -short flag (testing's built-in is named
// -test.short). Without -args the go command consumes and rewrites the flag;
// after -args it reaches the custom flag verbatim.
func TestMeasureBaselineArgsForwardsCollidingTestBinaryFlag(t *testing.T) {
	dir := setupTestBinaryFlagProject(t, false)

	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod/sub"}, "", []string{"-short"}); err != nil {
		t.Fatalf("go test's -short must not set the custom test-binary flag: %v", err)
	}
	if _, err := MeasureBaseline(context.Background(), dir, []string{"testmod/sub"}, "", []string{"-args", "-short"}); err == nil {
		t.Fatal("baseline succeeded: -args did not forward the colliding custom -short flag to the test binary")
	}
}

func TestNewPoolHonorsExecShort(t *testing.T) {
	t.Setenv("GOMUTANTS_TEST_SHORT", "")
	p := NewPool(1, ExecOpts{Short: true}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
	if !p.exec.Short {
		t.Fatal("NewPool(ExecOpts{Short: true}) cleared Short when GOMUTANTS_TEST_SHORT is unset")
	}
	p2 := NewPool(1, ExecOpts{Short: false}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
	if p2.exec.Short {
		t.Fatal("NewPool(ExecOpts{Short: false}) set Short when GOMUTANTS_TEST_SHORT is unset")
	}
}

func TestPoolRunSortsPendingByMutantOrder(t *testing.T) {
	p := NewPool(1, ExecOpts{}, TimeoutPolicy{Global: time.Second}, t.TempDir(), nil, ".", nil)
	mutants := []mutator.Mutant{
		{ID: 1, Pkg: "b", File: "/b.go", StartOffset: 10, Status: mutator.StatusPending},
		{ID: 2, Pkg: "a", File: "/b.go", StartOffset: 5, Status: mutator.StatusPending},
		{ID: 3, Pkg: "a", File: "/a.go", StartOffset: 1, Status: mutator.StatusPending},
		{ID: 4, Pkg: "a", File: "/a.go", StartOffset: 1, Status: mutator.StatusPending},
	}
	var order []int
	p.Run(context.Background(), mutants, func(m mutator.Mutant) {
		order = append(order, m.ID)
	})
	want := []int{3, 4, 2, 1}
	if !slices.Equal(order, want) {
		t.Errorf("dispatch order = %v, want %v", order, want)
	}
}

func TestMeasureBaselineAndRunCoverageBoundProcessTree(t *testing.T) {
	orig := execCommandContext
	t.Cleanup(func() { execCommandContext = orig })

	var lastCmd *exec.Cmd
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		lastCmd = exec.CommandContext(ctx, name, args...)
		return lastCmd
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _ = MeasureBaseline(ctx, t.TempDir(), []string{"testmod"}, "", nil)
	if lastCmd == nil {
		t.Fatal("MeasureBaseline did not invoke execCommandContext")
	}
	if lastCmd.WaitDelay != proctree.DrainDelay {
		t.Errorf("MeasureBaseline: cmd.WaitDelay = %v, want proctree.DrainDelay (%v)", lastCmd.WaitDelay, proctree.DrainDelay)
	}

	lastCmd = nil
	_, _ = RunCoverage(ctx, t.TempDir(), []string{"testmod"}, "", "", t.TempDir(), nil)
	if lastCmd == nil {
		t.Fatal("RunCoverage did not invoke execCommandContext")
	}
	if lastCmd.WaitDelay != proctree.DrainDelay {
		t.Errorf("RunCoverage: cmd.WaitDelay = %v, want proctree.DrainDelay (%v)", lastCmd.WaitDelay, proctree.DrainDelay)
	}
}
