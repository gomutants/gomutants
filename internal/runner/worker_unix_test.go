//go:build !windows

package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/gotest"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/proctree"
)

// deadPgid is above pid_max on Linux (2^22) and macOS (99999).
const deadPgid = 99999999

// TestScanGroupRSSSelf runs the real probe against our own process group.
func TestScanGroupRSSSelf(t *testing.T) {
	pgid, err := syscall.Getpgid(os.Getpid())
	if err != nil {
		t.Fatalf("Getpgid: %v", err)
	}
	table, err := scanGroupRSS(map[int]bool{pgid: true})
	if err != nil {
		t.Fatalf("scanGroupRSS: %v", err)
	}
	bytes := table[pgid]
	if bytes < 1<<20 {
		t.Errorf("scanGroupRSS(self pgid=%d) = %d bytes, want >= 1 MiB", pgid, bytes)
	}
	if bytes > 100*(1<<30) {
		t.Errorf("scanGroupRSS(self) = %d bytes, implausibly large", bytes)
	}
}

// TestScanGroupRSSNewProcessGroup probes a child started in its own process
// group (issue #107 regression: pgid != session ID).
func TestScanGroupRSSNewProcessGroup(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sleep", "60")
	proctree.Bound(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = proctree.Kill(cmd)
		_ = cmd.Wait()
	})

	pgid := cmd.Process.Pid
	var got int64
	for deadline := time.Now().Add(2 * time.Second); got <= 0 && time.Now().Before(deadline); {
		table, err := scanGroupRSS(map[int]bool{pgid: true})
		if err != nil {
			t.Fatalf("scanGroupRSS: %v", err)
		}
		got = table[pgid]
		if got <= 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if got <= 0 {
		t.Errorf("scanGroupRSS(child pgid=%d) = %d for 2s, want > 0", pgid, got)
	}
}

func startGroup(t *testing.T, argv ...string) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...)
	proctree.Bound(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", argv[0], err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = proctree.Kill(cmd)
		_ = cmd.Wait()
	})
	return cmd, pgid
}

func wantWarnedOnce(t *testing.T, stderr, cause string) {
	t.Helper()
	if n := strings.Count(stderr, "RSS cap is off"); n != 1 {
		t.Errorf("warned %d times, want once; stderr:\n%s", n, stderr)
	}
	if !strings.Contains(stderr, cause) {
		t.Errorf("warning doesn't name %q; stderr:\n%s", cause, stderr)
	}
}

// TestRSSMonitorOutageAndRecovery pins rssMonitor.tick's probe health state
// machine: 3 consecutive failures warn once, a success logs recovery once,
// an exited group neither resets nor increments the counter, and separate
// monitors have independent health state.
func TestRSSMonitorOutageAndRecovery(t *testing.T) {
	origScan := scanGroupRSSFunc
	t.Cleanup(func() { scanGroupRSSFunc = origScan })

	const (
		ok   = "ok"
		fail = "fail"
		gone = "gone"
	)
	var (
		next      string
		scanCalls int
	)
	scanGroupRSSFunc = func(watched map[int]bool) (map[int]int64, error) {
		scanCalls++
		switch next {
		case ok:
			out := make(map[int]int64, len(watched))
			for pgid := range watched {
				out[pgid] = 1024
			}
			return out, nil
		case fail:
			return nil, errors.New("fork/exec /bin/ps: resource temporarily unavailable")
		default:
			return map[int]int64{}, nil
		}
	}

	mon := newRSSMonitor()
	// Calling tick with no active watches is a no-op and must not scan.
	mon.tick()
	if scanCalls != 0 {
		t.Fatalf("tick with no active watches called scanGroupRSS %d times, want 0", scanCalls)
	}

	h := &rssHandle{mon: mon, pgid: deadPgid, cap: 1 << 20}
	mon.watches[h] = struct{}{}

	const (
		silent = ""
		off    = "RSS cap is off"
		backOn = "RSS cap is back on"
	)
	steps := []struct{ probe, prints string }{
		{fail, silent},
		{fail, silent},
		{gone, silent},
		{ok, silent},
		{fail, silent},
		{fail, silent},
		{gone, silent},
		{fail, off},
		{fail, silent},
		{ok, backOn},
		{ok, silent},
		{fail, silent},
		{fail, silent},
		{fail, off},
	}
	for i, s := range steps {
		next = s.probe
		out := captureStderr(t, func() { mon.tick() })
		if s.prints == silent && out != "" || s.prints != silent && !strings.Contains(out, s.prints) {
			t.Fatalf("step %d (%s) printed %q, want %q", i+1, s.probe, out, s.prints)
		}
	}

	// A second monitor has completely independent outage state (no global leak).
	mon2 := newRSSMonitor()
	mon2.watches[&rssHandle{mon: mon2, pgid: deadPgid, cap: 1 << 20}] = struct{}{}
	next = fail
	if out := captureStderr(t, func() { mon2.tick() }); out != "" {
		t.Errorf("fresh monitor warned on first failure: %q", out)
	}
}

// TestRSSMonitorGroupNotListed pins issue #107 outage detection when scan
// succeeds without listing a live process group vs an exited group.
func TestRSSMonitorGroupNotListed(t *testing.T) {
	origScan := scanGroupRSSFunc
	t.Cleanup(func() { scanGroupRSSFunc = origScan })
	scanGroupRSSFunc = func(map[int]bool) (map[int]int64, error) {
		return map[int]int64{}, nil
	}

	tickOutage := func(pgid int) string {
		mon := newRSSMonitor()
		mon.watches[&rssHandle{mon: mon, pgid: pgid, cap: 1 << 20}] = struct{}{}
		return captureStderr(t, func() {
			for range rssProbeOutageAfter + 1 {
				mon.tick()
			}
		})
	}

	t.Run("live group warns once", func(t *testing.T) {
		cmd, pgid := startGroup(t, "sleep", "60")
		out := tickOutage(pgid)
		wantWarnedOnce(t, out, errGroupNotListed.Error())

		// groupAlive uses signal 0, so sleep must still be alive for our SIGKILL.
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
			t.Errorf("sleep ended with %v, want SIGKILL", cmd.ProcessState)
		}
	})

	t.Run("group whose leader exited still counts as alive", func(t *testing.T) {
		cmd, pgid := startGroup(t, "sh", "-c", "sleep 60 &")
		if err := cmd.Wait(); err != nil {
			t.Fatalf("sh: %v", err)
		}
		out := tickOutage(pgid)
		wantWarnedOnce(t, out, errGroupNotListed.Error())
	})

	t.Run("exited group is silent", func(t *testing.T) {
		if out := tickOutage(deadPgid); out != "" {
			t.Errorf("stderr = %q, want empty for exited group", out)
		}
	})
}

// TestRSSMonitorSkipsHandleAddedMidScan ensures a watch registered while a
// scan is in flight is not treated as missing-while-alive on that tick.
func TestRSSMonitorSkipsHandleAddedMidScan(t *testing.T) {
	origScan := scanGroupRSSFunc
	t.Cleanup(func() { scanGroupRSSFunc = origScan })

	mon := newRSSMonitor()
	mon.watches[&rssHandle{mon: mon, pgid: deadPgid, cap: 1 << 20}] = struct{}{}
	cmd, livePgid := startGroup(t, "sleep", "60")
	_ = cmd

	scanGroupRSSFunc = func(map[int]bool) (map[int]int64, error) {
		// Simulate a new handle added while scan is running.
		mon.mu.Lock()
		mon.watches[&rssHandle{mon: mon, pgid: livePgid, cap: 1 << 20}] = struct{}{}
		mon.mu.Unlock()
		return map[int]int64{}, nil
	}

	mon.tick()
	if mon.fails != 0 {
		t.Errorf("mon.fails = %d, want 0 (newly added watch must not count as missing)", mon.fails)
	}
}

type lifecycleScanStub struct {
	blockNext   atomic.Bool
	inScan      chan struct{}
	releaseScan chan struct{}
	releaseOnce sync.Once
	h2Polled    chan struct{}
}

func newLifecycleScanStub(t *testing.T) *lifecycleScanStub {
	t.Helper()
	s := &lifecycleScanStub{
		inScan:      make(chan struct{}, 1),
		releaseScan: make(chan struct{}),
		h2Polled:    make(chan struct{}, 1),
	}
	t.Cleanup(s.release)
	return s
}

func (s *lifecycleScanStub) release() {
	s.releaseOnce.Do(func() { close(s.releaseScan) })
}

func (s *lifecycleScanStub) scan(watched map[int]bool) (map[int]int64, error) {
	if s.blockNext.CompareAndSwap(true, false) {
		s.inScan <- struct{}{}
		<-s.releaseScan
	}
	if watched[1002] && !watched[1001] {
		select {
		case s.h2Polled <- struct{}{}:
		default:
		}
	}
	out := make(map[int]int64, len(watched))
	for pgid := range watched {
		out[pgid] = 50
	}
	return out, nil
}

func waitSignal(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal(msg)
	}
}

func TestRSSMonitorWatchAndStopLifecycle(t *testing.T) {
	origPoll := monitorPollInterval
	origScan := scanGroupRSSFunc
	origKill := killCmdFunc
	t.Cleanup(func() {
		monitorPollInterval = origPoll
		scanGroupRSSFunc = origScan
		killCmdFunc = origKill
	})
	monitorPollInterval = 5 * time.Millisecond

	stub := newLifecycleScanStub(t)
	killCmdFunc = func(*exec.Cmd) error { return nil }
	scanGroupRSSFunc = stub.scan

	mon := newRSSMonitor()
	cmd1 := &exec.Cmd{Process: &os.Process{Pid: 1001}}
	cmd2 := &exec.Cmd{Process: &os.Process{Pid: 1002}}

	h1 := mon.watch(cmd1, 100)
	h2 := mon.watch(cmd2, 100)

	mon.mu.Lock()
	stopCh := mon.stopCh
	mon.mu.Unlock()
	if stopCh == nil {
		t.Fatal("watch did not initialize stopCh")
	}

	// Stopping h1 while h2 is still active must NOT stop the ticker.
	h1.stop()
	mon.mu.Lock()
	stillRunning := mon.stopCh == stopCh
	mon.mu.Unlock()
	if !stillRunning {
		t.Fatal("stopping first of two handles stopped the shared ticker")
	}

	// Confirm h2 continues to be polled after h1 stopped.
	waitSignal(t, stub.h2Polled, "remaining handle was not polled after stopping first handle")

	// Hold the next scan in flight, then stop the last handle and verify
	// stop() closes stopCh and waits for the in-flight tick to finish.
	stub.blockNext.Store(true)
	waitSignal(t, stub.inScan, "scan never entered blocking tick")

	stopReturned := make(chan struct{})
	go func() {
		defer close(stopReturned)
		h2.stop()
	}()

	select {
	case <-stopCh:
	case <-stopReturned:
		t.Fatal("stop returned without closing stopCh")
	case <-time.After(time.Second):
		t.Fatal("stop did not close stopCh")
	}

	select {
	case <-stopReturned:
		t.Fatal("stop returned before in-flight tick finished")
	case <-time.After(25 * time.Millisecond):
	}

	stub.release()
	waitSignal(t, stopReturned, "stop did not return after in-flight tick finished")

	// A subsequent watch/stop cycle must work cleanly after stopCh/doneCh reset.
	h3 := mon.watch(cmd1, 100)
	h3.stop()
}

func TestRSSMonitorApplyRSSSampleVisitsAllWatches(t *testing.T) {
	origKill := killCmdFunc
	t.Cleanup(func() { killCmdFunc = origKill })
	killCmdFunc = func(*exec.Cmd) error { return nil }

	for range 64 {
		mon := newRSSMonitor()
		unwatched := &rssHandle{mon: mon, pgid: 1, cap: 100}
		h1 := &rssHandle{mon: mon, pgid: 2, cap: 100}
		h2 := &rssHandle{mon: mon, pgid: 3, cap: 100}
		mon.watches[unwatched] = struct{}{}
		mon.watches[h1] = struct{}{}
		mon.watches[h2] = struct{}{}

		watched := map[int]bool{2: true, 3: true}
		table := map[int]int64{2: 50, 3: 60}
		anySuccess, anyMissingAlive := mon.applyRSSSample(watched, table)
		if !anySuccess || anyMissingAlive {
			t.Fatalf("applyRSSSample = (%v, %v), want (true, false)", anySuccess, anyMissingAlive)
		}
		if unwatched.peak != 0 || h1.peak != 50 || h2.peak != 60 {
			t.Fatalf("peaks = (%d, %d, %d), want (0, 50, 60)", unwatched.peak, h1.peak, h2.peak)
		}
	}
}

func TestRSSHandleRecordRSSKillsOnce(t *testing.T) {
	origKill := killCmdFunc
	t.Cleanup(func() { killCmdFunc = origKill })
	var kills int
	killCmdFunc = func(*exec.Cmd) error {
		kills++
		return nil
	}

	h := &rssHandle{cap: 100}
	h.recordRSS(150)
	h.recordRSS(200)
	if kills != 1 {
		t.Errorf("killCmdFunc called %d times, want 1", kills)
	}
	if !h.killed || h.peak != 200 {
		t.Errorf("killed=%v peak=%d, want true, 200", h.killed, h.peak)
	}
}

// TestMakeCmdSetpgid verifies makeCmd binds the process group via proctree.Bound.
func TestMakeCmdSetpgid(t *testing.T) {
	w := &Worker{projectDir: ".", policy: TimeoutPolicy{Global: time.Second}}
	cmd, _, _ := w.makeCmd(context.Background(), "go", w.projectDir, []string{"version"})
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Errorf("SysProcAttr = %+v, want Setpgid=true", cmd.SysProcAttr)
	}
	if cmd.WaitDelay != proctree.DrainDelay {
		t.Errorf("WaitDelay = %v, want proctree.DrainDelay (%v)", cmd.WaitDelay, proctree.DrainDelay)
	}
}

// TestWorkerTestRSSKillsRunaway verifies a test run over the cap measures the
// unmutated suite, keeps the cap when the suite fits, and classifies TIMED OUT.
func TestWorkerTestRSSKillsRunaway(t *testing.T) {
	mon := stubMonitor(t)
	w, m := fakeWorker(t, routeMap(coverage.LinePos{File: "f.go", Line: 1}, coverage.TestRef{Pkg: "m/calc", Name: "TestCalc"}), 30*time.Second)
	w.exec.MemoryCap = 2 << 20
	n := 0
	runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string {
			n++
			if n == 1 {
				mon.rss.Store(999999 * 1024)
			} else {
				mon.rss.Store(1024)
			}
			return []string{"sleep", "0.5"}
		})
	var result mutator.Mutant
	stderr := captureStderr(t, func() { result = w.Test(context.Background(), m) })
	if result.Status != mutator.StatusTimedOut {
		t.Errorf("Status=%v, want TimedOut", result.Status)
	}
	if mon.kills.Load() == 0 {
		t.Errorf("killCmdFunc never invoked")
	}
	if want := []string{"m/calc", "m/calc"}; !slices.Equal(runs.runs, want) {
		t.Errorf("runs = %v, want %v", runs.runs, want)
	}
	want := "gomutants: worker 0: testing m/calc went over the 2 MiB memory cap and was killed, treating as TIMED OUT\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// TestWorkerTestRSSKillsRunawayBuild verifies a build killed by the RSS cap
// reads directly as INFRA ERROR without any unmutated rebuild.
func TestWorkerTestRSSKillsRunawayBuild(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(999999 * 1024)
	w, m := fakeWorker(t, routeMap(coverage.LinePos{File: "f.go", Line: 1}, coverage.TestRef{Pkg: "m/calc", Name: "TestCalc"}), 30*time.Second)
	w.exec.MemoryCap = 3 << 20
	runs := fakeBuildsAndRuns(t,
		func(string) []string { return []string{"sh", "-c", "sleep 0.3; exit 1"} },
		func(string) []string { return []string{"true"} })

	const want = "gomutants: worker 0: building m/calc went over the 3 MiB memory cap and was killed, treating as INFRA ERROR (raise --memory-cap to test its mutants)\n"
	var result mutator.Mutant
	stderr := captureStderr(t, func() { result = w.Test(context.Background(), m) })
	if result.Status != mutator.StatusInfraError {
		t.Errorf("Status=%v, want InfraError", result.Status)
	}
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if wantBuilds := []string{"m/calc"}; len(runs.runs) != 0 || !slices.Equal(runs.builds, wantBuilds) {
		t.Errorf("builds = %v, runs = %v, want %v and no runs", runs.builds, runs.runs, wantBuilds)
	}
}

// TestWorkerTestBuildCancelledOverCapSaysNothing verifies ctx cancellation
// silences the build-cap stderr warning and leaves the mutant Pending.
func TestWorkerTestBuildCancelledOverCapSaysNothing(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(999999 * 1024)
	w, m := fakeWorker(t, nil, 30*time.Second)
	w.exec.MemoryCap = 3 << 20
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fakeBuildsAndRuns(t, func(string) []string {
		time.AfterFunc(150*time.Millisecond, cancel)
		return []string{"sh", "-c", "sleep 0.5; exit 1"}
	}, func(string) []string { return []string{"true"} })

	var got mutator.Mutant
	if stderr := captureStderr(t, func() { got = w.Test(ctx, m) }); stderr != "" {
		t.Errorf("stderr = %q, want nothing said on cancel", stderr)
	}
	if got.Status != mutator.StatusPending {
		t.Errorf("Status=%v, want Pending", got.Status)
	}
}

// TestWorkerTestRSSExactlyAtCapDoesNotKill pins the strict `rss > cap` check.
func TestWorkerTestRSSExactlyAtCapDoesNotKill(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}
	plusIdx := strings.IndexByte(string(src), '+')

	mon := stubMonitor(t) // reads 1024

	w, err := NewWorker(0, ExecOpts{MemoryCap: 1024}, t.TempDir(), TimeoutPolicy{Global: 30 * time.Second}, cache, dir, nil)
	if err != nil {
		t.Fatalf("NewWorker: %v", err)
	}

	m := mutator.Mutant{
		ID: 1, File: srcPath, Pkg: "testmod",
		StartOffset: plusIdx, EndOffset: plusIdx + 1,
		Replacement: "-", Status: mutator.StatusPending,
	}
	var result mutator.Mutant
	stderr := captureStderr(t, func() { result = w.Test(context.Background(), m) })
	if strings.Contains(stderr, "memory cap") {
		t.Errorf("stderr = %q, want no memory-kill line", stderr)
	}
	if result.Status == mutator.StatusTimedOut {
		t.Errorf("RSS == cap should not trigger kill")
	}
	if mon.kills.Load() != 0 {
		t.Errorf("killCmdFunc called %d times, want 0", mon.kills.Load())
	}
}

// TestWorkerTestMonitorGoroutineExits verifies the shared ticker stops when
// the last watch ends and never polls again after Worker.Test returns.
func TestWorkerTestMonitorGoroutineExits(t *testing.T) {
	dir := setupTestProject(t)
	srcPath := filepath.Join(dir, "add.go")
	src, _ := os.ReadFile(srcPath)
	cache := map[string][]byte{srcPath: src}
	plusIdx := strings.IndexByte(string(src), '+')

	origPoll := monitorPollInterval
	origScan := scanGroupRSSFunc
	t.Cleanup(func() {
		monitorPollInterval = origPoll
		scanGroupRSSFunc = origScan
	})
	monitorPollInterval = 50 * time.Millisecond

	var probeCalls atomic.Int32
	scanGroupRSSFunc = func(watched map[int]bool) (map[int]int64, error) {
		probeCalls.Add(1)
		out := make(map[int]int64, len(watched))
		for pgid := range watched {
			out[pgid] = 0
		}
		return out, nil
	}

	w, err := NewWorker(0, ExecOpts{}, t.TempDir(), TimeoutPolicy{Global: 30 * time.Second}, cache, dir, nil)
	if err != nil {
		t.Fatalf("NewWorker: %v", err)
	}

	m := mutator.Mutant{
		ID: 1, File: srcPath, Pkg: "testmod",
		StartOffset: plusIdx, EndOffset: plusIdx + 1,
		Replacement: "-", Status: mutator.StatusPending,
	}
	w.Test(context.Background(), m)

	atReturn := probeCalls.Load()
	time.Sleep(4 * monitorPollInterval)
	if growth := probeCalls.Load() - atReturn; growth > 0 {
		t.Errorf("probe polled %d more times after Test returned, want 0", growth)
	}
}

func recheckWorker(t *testing.T, global time.Duration, cmdFor func(pkg string) []string) (*Worker, mutator.Mutant, *[]string) {
	t.Helper()
	const calc, app = "m/calc", "m/app"
	tm := coverage.NewTestMapForTesting(coverage.TestMapFixture{
		Index:    map[coverage.LinePos][]coverage.TestRef{{File: "f.go", Line: 1}: {{Pkg: app, Name: "TestApp"}}},
		CrossPkg: true,
		TestDeps: map[string]map[string]bool{calc: {}, app: {calc: true}},
		Suites:   []coverage.Package{{ImportPath: calc}, {ImportPath: app}},
	})
	w, m := fakeWorker(t, tm, global)
	runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} }, cmdFor)
	return w, m, &runs.runs
}

func fakeWorker(t *testing.T, tm *coverage.TestMap, global time.Duration) (*Worker, mutator.Mutant) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "f.go")
	w, err := NewWorker(0, ExecOpts{}, t.TempDir(), TimeoutPolicy{Global: global}, map[string][]byte{file: []byte("package calc\n")}, t.TempDir(), tm)
	if err != nil {
		t.Fatalf("NewWorker: %v", err)
	}
	return w, mutator.Mutant{Pkg: "m/calc", File: file, CoverageFile: "f.go", Line: 1, Status: mutator.StatusPending}
}

type fakeRuns struct {
	builds, runs []string
}

func fakeBuildsAndRuns(t *testing.T, buildFor, runFor func(pkg string) []string) *fakeRuns {
	t.Helper()
	origArgs := testBinaryArgsFunc
	t.Cleanup(func() { testBinaryArgsFunc = origArgs })
	testBinaryArgsFunc = func(context.Context, string, string, string, string, []string) ([]string, error) { return nil, nil }
	got := &fakeRuns{}
	binPkg := map[string]string{}
	origStart := startCommandFunc
	t.Cleanup(func() { startCommandFunc = origStart })
	startCommandFunc = func(cmd *exec.Cmd) error {
		var argv []string
		if bin, ok := builtBin(cmd.Args); ok {
			pkg := lastArg(cmd.Args)
			got.builds = append(got.builds, pkg)
			argv = buildFor(pkg)
			if argv == nil {
				argv = []string{"true"}
			} else {
				binPkg[bin] = pkg
				if err := os.WriteFile(bin, nil, 0o755); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			pkg := binPkg[cmd.Path]
			got.runs = append(got.runs, pkg)
			argv = runFor(pkg)
		}
		path, err := exec.LookPath(argv[0])
		if err != nil {
			t.Fatalf("LookPath(%s): %v", argv[0], err)
		}
		cmd.Path, cmd.Args, cmd.Err = path, argv, nil
		return cmd.Start()
	}
	return got
}

func TestWorkerTestRecheckReusesBuilds(t *testing.T) {
	const calc, app = "m/calc", "m/app"
	tm := coverage.NewTestMapForTesting(coverage.TestMapFixture{
		Index:    map[coverage.LinePos][]coverage.TestRef{{File: "f.go", Line: 1}: {{Pkg: app, Name: "TestApp"}}},
		CrossPkg: true,
		TestDeps: map[string]map[string]bool{calc: {}, app: {calc: true}},
		Suites:   []coverage.Package{{ImportPath: calc}, {ImportPath: app}},
	})
	w, m := fakeWorker(t, tm, 30*time.Second)
	got := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} }, func(string) []string { return []string{"true"} })
	if r := w.Test(context.Background(), m); r.Status != mutator.StatusLived || !r.Rechecked {
		t.Fatalf("Status=%v Rechecked=%v, want re-checked LIVED", r.Status, r.Rechecked)
	}
	if want := []string{app, calc}; !slices.Equal(got.builds, want) {
		t.Errorf("builds = %v, want %v", got.builds, want)
	}
	if want := []string{app, calc, app}; !slices.Equal(got.runs, want) {
		t.Errorf("runs = %v, want %v", got.runs, want)
	}
	if left, _ := filepath.Glob(filepath.Join(w.binDir, "*.test")); len(left) != 0 {
		t.Errorf("binaries left behind: %v", left)
	}
}

func TestWorkerTestPackageWithoutTests(t *testing.T) {
	const calc, app = "m/calc", "m/app"
	tm := coverage.NewTestMapForTesting(coverage.TestMapFixture{
		Index:    map[coverage.LinePos][]coverage.TestRef{{File: "f.go", Line: 1}: {{Pkg: app, Name: "TestApp"}}},
		CrossPkg: true,
		TestDeps: map[string]map[string]bool{calc: {}, app: {calc: true}},
		Suites:   []coverage.Package{{ImportPath: calc}, {ImportPath: app}},
	})
	w, m := fakeWorker(t, tm, 30*time.Second)
	got := fakeBuildsAndRuns(t, func(pkg string) []string {
		if pkg == calc {
			return nil
		}
		return []string{"true"}
	}, func(string) []string { return []string{"true"} })
	if r := w.Test(context.Background(), m); r.Status != mutator.StatusLived {
		t.Fatalf("Status=%v, want LIVED", r.Status)
	}
	if want := []string{app, app}; !slices.Equal(got.runs, want) {
		t.Errorf("runs = %v, want %v", got.runs, want)
	}
}

func TestWorkerTestRunDeadline(t *testing.T) {
	const calc, app = "m/calc", "m/app"
	both := []coverage.TestRef{{Pkg: calc, Name: "TestCalc"}, {Pkg: app, Name: "TestApp"}}
	cases := []struct {
		name   string
		refs   []coverage.TestRef
		build  []string
		args   time.Duration
		run    []string
		appRun []string
		want   mutator.MutantStatus
	}{
		{"builds don't count", []coverage.TestRef{{Pkg: calc, Name: "TestCalc"}}, []string{"sleep", "1.2"}, 0, []string{"true"}, nil, mutator.StatusLived},
		{"reading args doesn't count", both, []string{"true"}, 600 * time.Millisecond, []string{"sleep", "0.3"}, nil, mutator.StatusLived},
		{"runs share it", both, []string{"true"}, 0, []string{"sleep", "0.6"}, nil, mutator.StatusTimedOut},
		{"a run leaves the rest", both, []string{"true"}, 0, []string{"sleep", "0.1"}, []string{"sleep", "0.5"}, mutator.StatusLived},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tm := coverage.NewTestMapForTesting(coverage.TestMapFixture{
				Index:  map[coverage.LinePos][]coverage.TestRef{{File: "f.go", Line: 1}: tc.refs},
				Suites: []coverage.Package{{ImportPath: calc}, {ImportPath: app}},
			})
			w, m := fakeWorker(t, tm, time.Second)
			fakeBuildsAndRuns(t, func(string) []string { return tc.build }, func(pkg string) []string {
				if pkg == app && tc.appRun != nil {
					return tc.appRun
				}
				return tc.run
			})
			testBinaryArgsFunc = func(context.Context, string, string, string, string, []string) ([]string, error) {
				time.Sleep(tc.args)
				return nil, nil
			}
			if got := w.runGroups(context.Background(), m, w.routeRuns(m), w.policy.For(w.testMap, m)); got != tc.want {
				t.Errorf("runGroups = %v, want %v", got, tc.want)
			}
		})
	}
}

func failRunStarts(err error) {
	fake := startCommandFunc
	startCommandFunc = func(cmd *exec.Cmd) error {
		if _, ok := builtBin(cmd.Args); ok {
			return fake(cmd)
		}
		return err
	}
}

func TestWorkerTestRunFailures(t *testing.T) {
	f1 := coverage.LinePos{File: "f.go", Line: 1}
	refs := []coverage.TestRef{{Pkg: "m/calc", Name: "TestCalc"}}
	cases := []struct {
		name    string
		tm      *coverage.TestMap
		args    error
		start   error
		timeout time.Duration
		want    mutator.MutantStatus
		log     string
	}{
		{"no directory", routeMap(f1, coverage.TestRef{Pkg: "m/other", Name: "TestOther"}), nil, nil, time.Second, mutator.StatusInfraError,
			"worker 0: no directory known for package m/other, treating as INFRA ERROR"},
		{"arguments unreadable", routeMap(f1, refs...), errors.New("go test -n: boom"), nil, time.Second, mutator.StatusInfraError,
			"worker 0: go test -n: boom, treating as INFRA ERROR"},
		{"start fails", routeMap(f1, refs...), nil, errors.New("injected start failure"), time.Second, mutator.StatusNotViable,
			"cmd.Start failed"},
		{"deadline spent by the start", routeMap(f1, refs...), nil, nil, 0, mutator.StatusTimedOut, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, m := fakeWorker(t, tc.tm, time.Second)
			fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} }, func(string) []string { return []string{"true"} })
			if tc.args != nil {
				testBinaryArgsFunc = func(context.Context, string, string, string, string, []string) ([]string, error) { return nil, tc.args }
			}
			if tc.start != nil {
				failRunStarts(tc.start)
			}
			var got mutator.MutantStatus
			captured := captureStderr(t, func() {
				got = w.runGroups(context.Background(), m, w.routeRuns(m), tc.timeout)
			})
			if got != tc.want {
				t.Errorf("runGroups = %v, want %v", got, tc.want)
			}
			if !strings.Contains(captured, tc.log) {
				t.Errorf("stderr = %q, want it to report %q", captured, tc.log)
			}
		})
	}
}

func TestWorkerTestDeadlineKillsProcessGroup(t *testing.T) {
	origDrain := proctree.DrainDelay
	t.Cleanup(func() { proctree.DrainDelay = origDrain })
	proctree.DrainDelay = 10 * time.Second
	runPastDeadlineWithHeldOutput(t, "the group killed at the 300ms deadline")
}

func runPastDeadlineWithHeldOutput(t *testing.T, want string) {
	t.Helper()
	w, m := fakeWorker(t, routeMap(coverage.LinePos{File: "f.go", Line: 1}, coverage.TestRef{Pkg: "m/calc", Name: "TestCalc"}), time.Second)
	fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string { return []string{"sh", "-c", "sleep 3 & sleep 3"} })
	start := time.Now()
	if got := w.runGroups(context.Background(), m, w.routeRuns(m), 300*time.Millisecond); got != mutator.StatusTimedOut {
		t.Errorf("runGroups = %v, want TIMED OUT", got)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("runGroups took %v, want %s", took, want)
	}
}

func TestWorkerTestBuildDeadline(t *testing.T) {
	origBuild, origDrain := buildTimeout, proctree.DrainDelay
	t.Cleanup(func() { buildTimeout, proctree.DrainDelay = origBuild, origDrain })
	buildTimeout, proctree.DrainDelay = 300*time.Millisecond, 10*time.Second
	w, m := fakeWorker(t, routeMap(coverage.LinePos{File: "f.go", Line: 1}, coverage.TestRef{Pkg: "m/calc", Name: "TestCalc"}), time.Minute)
	fakeBuildsAndRuns(t, func(string) []string { return []string{"sh", "-c", "sleep 3 & sleep 3"} },
		func(string) []string { return []string{"true"} })
	start := time.Now()
	var got mutator.MutantStatus
	stderr := captureStderr(t, func() {
		got = w.runGroups(context.Background(), m, w.routeRuns(m), time.Minute)
	})
	if got != mutator.StatusInfraError {
		t.Errorf("runGroups = %v, want INFRA ERROR", got)
	}
	wantStderr := "gomutants: worker 0: building m/calc took over 300ms, treating as INFRA ERROR\n"
	if stderr != wantStderr {
		t.Errorf("stderr = %q, want %q", stderr, wantStderr)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("runGroups took %v, want the build's group killed at 300ms", took)
	}
}

// TestWorkerRunGroupsSubtractsElapsedBudget pins `left -= r.ran` in runGroups:
// two packages sharing a 320ms budget where pkg 1 takes 220ms (leaving 100ms)
// and pkg 2 takes 150ms must time out on pkg 2. Mutating `-=` to `+=` (540ms)
// or `=` (220ms) both give pkg 2 enough budget to pass.
func TestWorkerRunGroupsSubtractsElapsedBudget(t *testing.T) {
	w, m, _ := recheckWorker(t, time.Minute, func(pkg string) []string {
		if pkg == "m/calc" {
			return []string{"sleep", "0.22"}
		}
		return []string{"sleep", "0.15"}
	})
	runs := []pkgRun{{pkg: "m/calc"}, {pkg: "m/app"}}
	if got := w.runGroups(context.Background(), m, runs, 320*time.Millisecond); got != mutator.StatusTimedOut {
		t.Errorf("runGroups = %v, want TIMED OUT", got)
	}
}

func TestWorkerTestDeadlineDrainsBounded(t *testing.T) {
	origDrain := proctree.DrainDelay
	t.Cleanup(func() { proctree.DrainDelay = origDrain })
	proctree.DrainDelay = 200 * time.Millisecond
	t.Cleanup(proctree.FailGroupKillForTesting())
	runPastDeadlineWithHeldOutput(t, "wait cut off 200ms past 300ms deadline")
}

func TestWorkerTestRunOutputIsNoBuild(t *testing.T) {
	w, m := fakeWorker(t, routeMap(coverage.LinePos{File: "f.go", Line: 1}, coverage.TestRef{Pkg: "m/calc", Name: "TestCalc"}), time.Minute)
	fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string {
			return []string{"sh", "-c", `printf 'FAIL\tm [build failed]\nresource temporarily unavailable\n'; exit 1`}
		})
	if got := w.runGroups(context.Background(), m, w.routeRuns(m), time.Minute); got != mutator.StatusKilled {
		t.Errorf("runGroups = %v, want KILLED", got)
	}
}

func builtBin(args []string) (string, bool) {
	if len(args) < 5 || args[1] != "test" || args[2] != "-c" || args[3] != "-o" {
		return "", false
	}
	return args[4], true
}

func TestWorkerTestRecheckDeadlinePerPackage(t *testing.T) {
	w, m, started := recheckWorker(t, time.Second, func(string) []string { return []string{"sleep", "0.6"} })
	got := w.Test(context.Background(), m)
	if got.Status != mutator.StatusLived || !got.Rechecked {
		t.Errorf("Status=%v Rechecked=%v, want re-checked LIVED", got.Status, got.Rechecked)
	}
	if want := []string{"m/app", "m/calc", "m/app"}; !slices.Equal(*started, want) {
		t.Errorf("runs = %v, want %v", *started, want)
	}
}

func TestWorkerTestRecheckStopsAtKill(t *testing.T) {
	runs := 0
	w, m, started := recheckWorker(t, 30*time.Second, func(string) []string {
		runs++
		if runs == 1 {
			return []string{"true"}
		}
		return []string{"false"}
	})
	got := w.Test(context.Background(), m)
	if got.Status != mutator.StatusKilled || !got.Rechecked {
		t.Errorf("Status=%v Rechecked=%v, want KILLED by re-check", got.Status, got.Rechecked)
	}
	if want := []string{"m/app", "m/calc"}; !slices.Equal(*started, want) {
		t.Errorf("runs = %v, want %v", *started, want)
	}
}

func TestWorkerTestHeavySuiteRaisesCap(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(3 << 20)
	w, m := fakeWorker(t, nil, 30*time.Second)
	w.exec.MemoryCap = 2 << 20
	runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string { return []string{"sleep", "0.3"} })
	var overlays []bool
	fake := startCommandFunc
	startCommandFunc = func(cmd *exec.Cmd) error {
		if cmd.WaitDelay != proctree.DrainDelay {
			t.Errorf("%v: WaitDelay = %v, want proctree.DrainDelay", cmd.Args, cmd.WaitDelay)
		}
		if _, ok := builtBin(cmd.Args); ok {
			overlays = append(overlays, slices.ContainsFunc(cmd.Args, func(a string) bool { return strings.HasPrefix(a, "-overlay=") }))
		} else if cmd.Env == nil {
			t.Errorf("%v: Env is nil", cmd.Args)
		}
		return fake(cmd)
	}

	var got mutator.Mutant
	stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusLived {
		t.Errorf("Status=%v, want LIVED", got.Status)
	}
	if want := []string{"m/calc", "m/calc", "m/calc"}; !slices.Equal(runs.runs, want) {
		t.Errorf("runs = %v, want %v", runs.runs, want)
	}
	if want := []bool{true, false}; !slices.Equal(overlays, want) {
		t.Errorf("overlays = %v, want %v", overlays, want)
	}
	if want := "gomutants: worker 0: m/calc's tests use 3 MiB without a mutant, so their memory cap is raised to 6 MiB\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}

	stderr = captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusLived || len(runs.runs) != 4 || stderr != "" {
		t.Errorf("Status=%v, runs = %v, stderr = %q, want LIVED from one more run", got.Status, runs.runs, stderr)
	}

	mon.rss.Store(999999 * 1024)
	stderr = captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusTimedOut || len(runs.runs) != 5 {
		t.Errorf("Status=%v, runs = %v, want TIMED OUT", got.Status, runs.runs)
	}
	if want := "gomutants: worker 0: testing m/calc went over the 6 MiB memory cap and was killed, treating as TIMED OUT\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestWorkerTestRecheckHeavySuitesStayLived(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(3 << 20)
	w, m, started := recheckWorker(t, 30*time.Second, func(string) []string { return []string{"sleep", "0.3"} })
	w.exec.MemoryCap = 2 << 20
	var got mutator.Mutant
	stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusLived || !got.Rechecked {
		t.Errorf("Status=%v Rechecked=%v, want re-checked LIVED", got.Status, got.Rechecked)
	}
	if want := []string{"m/app", "m/app", "m/app", "m/calc", "m/calc", "m/calc", "m/app"}; !slices.Equal(*started, want) {
		t.Errorf("runs = %v, want %v", *started, want)
	}
	want := "gomutants: worker 0: m/app's tests use 3 MiB without a mutant, so their memory cap is raised to 6 MiB\n" +
		"gomutants: worker 0: m/calc's tests use 3 MiB without a mutant, so their memory cap is raised to 6 MiB\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestWorkerTestSuiteOverCeilingIsInfraError(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(999999 * 1024)
	w, m := fakeWorker(t, nil, 30*time.Second)
	w.exec.MemoryCap = 2 << 20
	runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string { return []string{"sleep", "0.3"} })
	var got mutator.Mutant
	stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusInfraError || len(runs.runs) != 2 {
		t.Errorf("Status=%v, runs = %v, want INFRA ERROR from 2 runs", got.Status, runs.runs)
	}
	const overCap = "gomutants: worker 0: testing m/calc went over the 2 MiB memory cap, and its tests go over 8 MiB without a mutant, treating as INFRA ERROR\n"
	want := "gomutants: worker 0: m/calc's tests go over 8 MiB without a mutant; raise --memory-cap to test its mutants\n" + overCap
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	stderr = captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusInfraError || len(runs.runs) != 3 || stderr != overCap {
		t.Errorf("Status=%v, runs = %v, stderr = %q, want INFRA ERROR and %q", got.Status, runs.runs, stderr, overCap)
	}
	if got := w.suiteCaps.get("m/calc", w.exec.MemoryCap); got != w.exec.MemoryCap {
		t.Errorf("m/calc cap = %d, want base %d", got, w.exec.MemoryCap)
	}
}

// TestSuiteCapsCancelledNotCached verifies a cancelled measurement is never
// permanently cached, so a subsequent healthy call still measures the suite.
func TestSuiteCapsCancelledNotCached(t *testing.T) {
	caps := &suiteCaps{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	res := caps.measure(ctx, "m/p", func() suiteCapResult {
		calls++
		return suiteCapResult{}
	})
	if res.cap != 0 || calls != 1 {
		t.Fatalf("cancelled measure = (%+v, calls=%d), want (zero, 1)", res, calls)
	}
	res = caps.measure(context.Background(), "m/p", func() suiteCapResult {
		calls++
		return suiteCapResult{cap: 6 << 20}
	})
	if res.cap != 6<<20 || calls != 2 {
		t.Errorf("retry after cancel = (%+v, calls=%d), want (6 MiB, 2)", res, calls)
	}
	if got := caps.get("m/p", 2<<20); got != 6<<20 {
		t.Errorf("get = %d, want 6 MiB", got)
	}
}

func TestWorkerTestMemCapIsTheWorkers(t *testing.T) {
	t.Run("build", func(t *testing.T) {
		mon := stubMonitor(t)
		mon.rss.Store(999999 * 1024)
		w, m := fakeWorker(t, nil, 30*time.Second)
		w.exec.MemoryCap = 5 << 20
		fakeBuildsAndRuns(t, func(string) []string { return []string{"sh", "-c", "sleep 0.3; exit 1"} },
			func(string) []string { return []string{"true"} })
		stderr := captureStderr(t, func() { w.Test(context.Background(), m) })
		want := "gomutants: worker 0: building m/calc went over the 5 MiB memory cap and was killed, treating as INFRA ERROR (raise --memory-cap to test its mutants)\n"
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})
	t.Run("raised", func(t *testing.T) {
		mon := stubMonitor(t)
		mon.rss.Store(5 << 20)
		w, m := fakeWorker(t, nil, 30*time.Second)
		w.exec.MemoryCap = 4 << 20
		fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
			func(string) []string { return []string{"sleep", "0.3"} })
		var got mutator.Mutant
		stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
		if got.Status != mutator.StatusLived {
			t.Errorf("Status=%v, want LIVED", got.Status)
		}
		if want := "gomutants: worker 0: m/calc's tests use 5 MiB without a mutant, so their memory cap is raised to 10 MiB\n"; stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})
	t.Run("over ceiling", func(t *testing.T) {
		mon := stubMonitor(t)
		mon.rss.Store(999999 * 1024)
		w, m := fakeWorker(t, nil, 30*time.Second)
		w.exec.MemoryCap = 3 << 20
		fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
			func(string) []string { return []string{"sleep", "0.3"} })
		stderr := captureStderr(t, func() { w.Test(context.Background(), m) })
		want := "gomutants: worker 0: m/calc's tests go over 12 MiB without a mutant; raise --memory-cap to test its mutants\n" +
			"gomutants: worker 0: testing m/calc went over the 3 MiB memory cap, and its tests go over 12 MiB without a mutant, treating as INFRA ERROR\n"
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})
}

func TestWorkerTestNoMemCapNeverKills(t *testing.T) {
	for _, memCap := range []int64{0, config.NoMemoryCap} {
		t.Run(fmt.Sprint(memCap), func(t *testing.T) {
			mon := stubMonitor(t)
			mon.rss.Store(999999 * 1024)
			var polls atomic.Int32
			probe := scanGroupRSSFunc
			scanGroupRSSFunc = func(watched map[int]bool) (map[int]int64, error) {
				polls.Add(1)
				return probe(watched)
			}
			w, m := fakeWorker(t, nil, 30*time.Second)
			w.exec.MemoryCap = memCap
			runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"sleep", "0.3"} },
				func(string) []string { return []string{"sleep", "0.3"} })
			var got mutator.Mutant
			stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
			if got.Status != mutator.StatusLived || mon.kills.Load() != 0 || len(runs.runs) != 1 || stderr != "" {
				t.Errorf("Status=%v, kills=%d, runs=%v, stderr=%q", got.Status, mon.kills.Load(), runs.runs, stderr)
			}

			cmd, _, _ := w.makeCmd(context.Background(), "sleep", t.TempDir(), []string{"0.3"})
			res, err := w.runMonitored(cmd, memCap)
			if err != nil {
				t.Fatalf("runMonitored: %v", err)
			}
			if res.memKilled || res.peak != 0 || polls.Load() != 0 {
				t.Errorf("memKilled=%v peak=%d polls=%d, want zero", res.memKilled, res.peak, polls.Load())
			}
		})
	}

	stubMonitor(t).rss.Store(999999 * 1024)
	w, _ := fakeWorker(t, nil, 30*time.Second)
	w.exec.MemoryCap = 2 << 20
	cmd, _, _ := w.makeCmd(context.Background(), "sleep", t.TempDir(), []string{"0.3"})
	res, err := w.runMonitored(cmd, 1)
	if err != nil {
		t.Fatalf("runMonitored: %v", err)
	}
	if !res.memKilled {
		t.Error("1-byte cap killed nothing")
	}
}

func TestRunMonitoredNoCapReportsFailure(t *testing.T) {
	w, _ := fakeWorker(t, nil, 30*time.Second)
	cmd, _, _ := w.makeCmd(context.Background(), "false", t.TempDir(), nil)
	if res, err := w.runMonitored(cmd, config.NoMemoryCap); err != nil || res.runErr == nil {
		t.Errorf("runMonitored(false) = %+v, %v, want exit error", res, err)
	}
}

func TestWorkerTestSuiteMeasureFailureKept(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(999999 * 1024)
	w, m := fakeWorker(t, nil, 30*time.Second)
	w.exec.MemoryCap = 2 << 20
	n := 0
	runs := fakeBuildsAndRuns(t, func(string) []string {
		n++
		if n == 2 {
			return []string{"false"}
		}
		return []string{"true"}
	}, func(string) []string { return []string{"sleep", "0.3"} })
	const overCap = "gomutants: worker 0: testing m/calc went over the 2 MiB memory cap, and its tests couldn't be measured without a mutant, treating as INFRA ERROR\n"
	wants := []string{
		"gomutants: worker 0: can't measure the memory m/calc's tests use without a mutant: building it: exit status 1\n" + overCap,
		overCap,
	}
	for _, want := range wants {
		var got mutator.Mutant
		stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
		if got.Status != mutator.StatusInfraError {
			t.Errorf("Status=%v, want InfraError", got.Status)
		}
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
	if want := []string{"m/calc", "m/calc", "m/calc"}; !slices.Equal(runs.builds, want) {
		t.Errorf("builds = %v, want %v", runs.builds, want)
	}
}

func TestWorkerTestCancelledRunSaysNothing(t *testing.T) {
	cases := []struct {
		name            string
		mutants, cancel int
	}{
		{"measuring", 1, 2},
		{"measured", 2, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mon := stubMonitor(t)
			w, m := fakeWorker(t, nil, 30*time.Second)
			w.exec.MemoryCap = 2 << 20
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
				cancellingRuns(mon, []int64{999999 * 1024, 1 << 20, 999999 * 1024}, tc.cancel, cancel))
			for range tc.mutants - 1 {
				captureStderr(t, func() { w.Test(ctx, m) })
			}
			if stderr := captureStderr(t, func() { w.Test(ctx, m) }); stderr != "" {
				t.Errorf("stderr = %q, want nothing said", stderr)
			}
			if len(runs.runs) != tc.cancel {
				t.Errorf("%d runs, want %d", len(runs.runs), tc.cancel)
			}
		})
	}
}

func cancellingRuns(mon *monitorStub, rss []int64, cancelAt int, cancel func()) func(string) []string {
	n := 0
	return func(string) []string {
		n++
		mon.rss.Store(rss[n-1])
		if n == cancelAt {
			time.AfterFunc(100*time.Millisecond, cancel)
		}
		return []string{"sleep", "0.3"}
	}
}

func TestMeasureSuiteCap(t *testing.T) {
	const tests = "gomutants: worker 0: m/calc's tests "
	cases := []struct {
		name   string
		rss    int64
		run    []string
		global time.Duration
		poll   time.Duration
		want   suiteCapResult
		stderr string
	}{
		{name: "failed", rss: 3 << 20, run: []string{"sh", "-c", "sleep 0.3; exit 1"}, global: 30 * time.Second, want: suiteCapResult{cap: 6 << 20},
			stderr: tests + "failed without a mutant, so the 3 MiB they were seen to use may be less than they need\n" +
				tests + "use 3 MiB without a mutant, so their memory cap is raised to 6 MiB\n"},
		{name: "past the deadline", rss: 3 << 20, run: []string{"sleep", "5"}, global: 300 * time.Millisecond, want: suiteCapResult{cap: 6 << 20},
			stderr: tests + "ran past their deadline without a mutant, so the 3 MiB they were seen to use may be less than they need\n" +
				tests + "use 3 MiB without a mutant, so their memory cap is raised to 6 MiB\n"},
		{name: "limited to the ceiling", rss: 5 << 20, run: []string{"sleep", "0.3"}, global: 30 * time.Second, want: suiteCapResult{cap: 8 << 20},
			stderr: tests + "use 5 MiB without a mutant, so their memory cap is raised to 8 MiB\n"},
		{name: "over the ceiling", rss: 999999 * 1024, run: []string{"sleep", "0.3"}, global: 30 * time.Second, want: suiteCapResult{overCeiling: true},
			stderr: tests + "go over 8 MiB without a mutant; raise --memory-cap to test its mutants\n"},
		{name: "probe reads nothing", rss: 0, run: []string{"sleep", "1.25"}, global: 30 * time.Second, poll: 500 * time.Millisecond, want: suiteCapResult{},
			stderr: "gomutants: worker 0: can't measure the memory m/calc's tests use without a mutant: no reading of its memory came back\n"},
		{name: "over within two polls", rss: 0, run: []string{"sleep", "0.75"}, global: 30 * time.Second, poll: 500 * time.Millisecond, want: suiteCapResult{cap: 2 << 20}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mon := stubMonitor(t)
			if tc.poll != 0 {
				monitorPollInterval = tc.poll
			}
			mon.rss.Store(tc.rss)
			w, _ := fakeWorker(t, nil, tc.global)
			w.exec.MemoryCap = 2 << 20
			fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} }, func(string) []string { return tc.run })
			var got suiteCapResult
			stderr := captureStderr(t, func() { got = w.measureSuite(context.Background(), "m/calc", t.TempDir(), nil) })
			if got != tc.want {
				t.Errorf("measureSuite = %+v, want %+v", got, tc.want)
			}
			if stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.stderr)
			}
		})
	}
	t.Run("exact two-poll boundary succeeds", func(t *testing.T) {
		mon := stubMonitor(t)
		mon.rss.Store(0)
		origSince := sinceFunc
		t.Cleanup(func() { sinceFunc = origSince })
		sinceFunc = func(time.Time) time.Duration { return 2 * monitorPollInterval }
		w, _ := fakeWorker(t, nil, 30*time.Second)
		w.exec.MemoryCap = 2 << 20
		fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} }, func(string) []string { return []string{"true"} })
		var got suiteCapResult
		stderr := captureStderr(t, func() { got = w.measureSuite(context.Background(), "m/calc", t.TempDir(), nil) })
		if got != (suiteCapResult{cap: 2 << 20}) {
			t.Errorf("measureSuite at exact boundary = %+v, want cap=2MiB", got)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
	})
}

func TestMeasureSuiteFails(t *testing.T) {
	const why = "gomutants: worker 0: can't measure the memory m/calc's tests use without a mutant: "
	startErr := errors.New("inject")
	cases := []struct {
		name       string
		start      int
		build, run []string
		cancel     time.Duration
		want       string
	}{
		{name: "build fails to start", start: 1, build: []string{"true"}, run: []string{"true"}, want: why + "inject\n"},
		{name: "run fails to start", start: 2, build: []string{"true"}, run: []string{"true"}, want: why + "inject\n"},
		{name: "build fails", build: []string{"sh", "-c", "echo 'undefined: x' >&2; exit 1"}, run: []string{"true"},
			want: why + "building it: exit status 1\nundefined: x\n"},
		{name: "build cancelled", build: []string{"sleep", "5"}, run: []string{"true"}, cancel: 100 * time.Millisecond},
		{name: "run cancelled", build: []string{"true"}, run: []string{"sleep", "5"}, cancel: 100 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubMonitor(t)
			w, _ := fakeWorker(t, nil, 30*time.Second)
			w.exec.MemoryCap = 2 << 20
			fakeBuildsAndRuns(t, func(string) []string { return tc.build }, func(string) []string { return tc.run })
			failStart(tc.start, startErr)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel > 0 {
				time.AfterFunc(tc.cancel, cancel)
			}
			var got suiteCapResult
			stderr := captureStderr(t, func() { got = w.measureSuite(ctx, "m/calc", t.TempDir(), nil) })
			if got != (suiteCapResult{}) {
				t.Errorf("measureSuite = %+v, want zero", got)
			}
			if stderr != tc.want {
				t.Errorf("stderr = %q, want %q", stderr, tc.want)
			}
			if _, err := os.Stat(filepath.Join(w.binDir, "worker-0-suite.test")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("suite binary left behind: %v", err)
			}
		})
	}
}

func failStart(nth int, err error) {
	fake := startCommandFunc
	n := 0
	startCommandFunc = func(cmd *exec.Cmd) error {
		n++
		if n == nth {
			return err
		}
		return fake(cmd)
	}
}

func TestWorkerTestDeadlineMeasuresNothing(t *testing.T) {
	stubMonitor(t)
	w, m := fakeWorker(t, nil, 200*time.Millisecond)
	w.exec.MemoryCap = 2 << 20
	runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string { return []string{"sleep", "5"} })
	var got mutator.Mutant
	stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusTimedOut {
		t.Errorf("Status=%v, want TimedOut", got.Status)
	}
	if len(runs.runs) != 1 || stderr != "" {
		t.Errorf("runs = %v, stderr = %q", runs.runs, stderr)
	}
}

func TestWorkerTestMemKillAfterFailureIsKilled(t *testing.T) {
	mon := stubMonitor(t)
	mon.rss.Store(999999 * 1024)
	w, m := fakeWorker(t, nil, 30*time.Second)
	w.exec.MemoryCap = 2 << 20
	runs := fakeBuildsAndRuns(t, func(string) []string { return []string{"true"} },
		func(string) []string { return []string{"sh", "-c", "echo '--- FAIL: TestCalc'; sleep 0.5; exit 1"} })
	var got mutator.Mutant
	stderr := captureStderr(t, func() { got = w.Test(context.Background(), m) })
	if got.Status != mutator.StatusKilled {
		t.Errorf("Status=%v, want KILLED", got.Status)
	}
	if mon.kills.Load() == 0 {
		t.Errorf("monitor never killed the run")
	}
	if len(runs.runs) != 1 || stderr != "" {
		t.Errorf("runs = %v, stderr = %q", runs.runs, stderr)
	}
}

type monitorStub struct {
	rss   atomic.Int64
	kills atomic.Int32
}

func stubMonitor(t *testing.T) *monitorStub {
	t.Helper()
	origPoll := monitorPollInterval
	origScan := scanGroupRSSFunc
	origKill := killCmdFunc
	t.Cleanup(func() {
		monitorPollInterval = origPoll
		scanGroupRSSFunc = origScan
		killCmdFunc = origKill
	})
	monitorPollInterval = 50 * time.Millisecond
	mon := &monitorStub{}
	mon.rss.Store(1024)
	scanGroupRSSFunc = func(watched map[int]bool) (map[int]int64, error) {
		out := make(map[int]int64, len(watched))
		v := mon.rss.Load()
		for pgid := range watched {
			out[pgid] = v
		}
		return out, nil
	}
	killCmdFunc = func(*exec.Cmd) error {
		mon.kills.Add(1)
		return nil
	}
	return mon
}

const slowLinkDelay = 3 * time.Second

func onLinkGoflags(t *testing.T, onLink string) string {
	t.Helper()
	return onToolGoflags(t, "link", onLink)
}

func onToolGoflags(t *testing.T, tool, onRun string) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "on"+tool+".sh")
	script := "#!/bin/sh\n" +
		"if [ \"$(basename \"$1\")\" = " + tool + " ] && [ \"$2\" != -V=full ]; then " + onRun + "; fi\n" +
		"exec \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return "-toolexec=" + wrapper
}

func slowLinkGoflags(t *testing.T) string {
	t.Helper()
	return onLinkGoflags(t, "sleep "+strconv.Itoa(int(slowLinkDelay/time.Second)))
}

func addWorker(t *testing.T, body string, imports ...string) (*Worker, TimeoutPolicy, mutator.Mutant) {
	t.Helper()
	dir := t.TempDir()
	src := fmt.Sprintf("package testpkg\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n\n// %d\n", time.Now().UnixNano())
	var extra string
	for _, imp := range imports {
		extra += "\t\"" + imp + "\"\n"
	}
	testSrc := "package testpkg\n\nimport (\n" + extra + "\t\"testing\"\n\t\"time\"\n)\n\nvar _ = time.Second\n\n" +
		"func TestAdd(t *testing.T) {\n\t" + body + "\n}\n"
	for name, content := range map[string]string{
		"go.mod": "module testmod\n\ngo 1.26\n", "add.go": src, "add_test.go": testSrc,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tm := coverage.NewTestMapForTesting(coverage.TestMapFixture{
		Durations: map[coverage.TestRef]time.Duration{{Pkg: "testmod", Name: "TestAdd"}: 10 * time.Millisecond},
		Index:     map[coverage.LinePos][]coverage.TestRef{{File: "testmod/add.go", Line: 4}: {{Pkg: "testmod", Name: "TestAdd"}}},
	})
	policy := TimeoutPolicy{Global: time.Minute, Margin: 3, Min: time.Second, Adaptive: true}
	file := filepath.Join(dir, "add.go")
	w, err := NewWorker(0, ExecOpts{}, t.TempDir(), policy, map[string][]byte{file: []byte(src)}, dir, tm)
	if err != nil {
		t.Fatalf("NewWorker: %v", err)
	}
	plus := strings.Index(src, "+")
	m := mutator.Mutant{
		ID: 1, File: file, Pkg: "testmod", CoverageFile: "testmod/add.go", Line: 4,
		StartOffset: plus, EndOffset: plus + 1, Replacement: "-",
		Status: mutator.StatusPending,
	}
	return w, policy, m
}

func TestWorkerTestDeadlineExcludesBuild(t *testing.T) {
	t.Setenv("GOFLAGS", slowLinkGoflags(t))
	cases := []struct {
		name string
		test string
		want mutator.MutantStatus
	}{
		{"killed", "if Add(1, 2) != 3 {\n\t\tt.Fatal(\"add\")\n\t}", mutator.StatusKilled},
		{"lived", "_ = Add(1, 2)", mutator.StatusLived},
		{"hangs", "time.Sleep(time.Minute)", mutator.StatusTimedOut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, policy, m := addWorker(t, tc.test)
			if got := w.policy.For(w.testMap, m); got != time.Second {
				t.Fatalf("policy.For = %v, want 1s floor", got)
			}
			got := w.Test(context.Background(), m)
			if got.Status != tc.want {
				t.Errorf("Status=%v after %v, want %v", got.Status, got.Duration.Round(time.Millisecond), tc.want)
			}
			if limit := policy.Global / 2; got.Duration > limit {
				t.Errorf("Test took %v, want under %v", got.Duration.Round(time.Millisecond), limit)
			}
		})
	}
}

func TestWorkerTestKilledLinkIsInfraError(t *testing.T) {
	t.Setenv("GOFLAGS", onLinkGoflags(t, "kill -KILL $$"))
	w, _, m := addWorker(t, "_ = Add(1, 2)")
	if got := w.Test(context.Background(), m); got.Status != mutator.StatusInfraError {
		t.Errorf("Status=%v, want %v", got.Status, mutator.StatusInfraError)
	}
}

func fakeGoFirstOnPath(t *testing.T) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo fake; exit 0; fi\nexec '" + goBin + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestWorkerTestRunsToolchainGo(t *testing.T) {
	fakeGoFirstOnPath(t)
	goroot, err := gotest.GOROOT(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := "_ = Add(1, 2)\n\tout, err := exec.Command(\"go\", \"version\").Output()\n" +
		"\tif err != nil || strings.TrimSpace(string(out)) == \"fake\" {\n\t\tt.Fatalf(\"go version = (%q, %v)\", out, err)\n\t}"
	for _, tc := range []struct {
		goroot string
		want   mutator.MutantStatus
	}{
		{"", mutator.StatusKilled},
		{goroot, mutator.StatusLived},
	} {
		w, _, m := addWorker(t, body, "os/exec", "strings")
		w.exec.GOROOT = tc.goroot
		if got := w.Test(context.Background(), m); got.Status != tc.want {
			t.Errorf("goroot=%q: Status=%v, want %v", tc.goroot, got.Status, tc.want)
		}
	}
}
