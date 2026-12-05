//go:build !windows

package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/gomutants/gomutants/internal/proctree"
)

// rssProbeOutageAfter is how many consecutive failed ticks trigger a single
// outage warning on stderr.
const rssProbeOutageAfter = 3

var (
	// scanGroupRSSFunc returns memory usage (bytes) for each watched pgid found
	// in the host process table. Swappable in tests.
	scanGroupRSSFunc = scanGroupRSS
	// killCmdFunc terminates a command's process tree when it exceeds its RSS
	// cap. Swappable in tests.
	killCmdFunc = proctree.Kill
	// errGroupNotListed reports that a live watched process group was missing
	// from the process-table scan (issue #107).
	errGroupNotListed = errors.New("no process of the group is listed")
)

// rssMonitor polls the host process table once per monitorPollInterval while
// at least one command is being watched, tracking each watched group's peak
// memory and killing any group whose memory exceeds its cap.
//
// One monitor is owned by each Pool.Run (or standalone Worker), eliminating
// package-global mutable state and per-command polling goroutines.
type rssMonitor struct {
	mu      sync.Mutex
	watches map[*rssHandle]struct{}
	stopCh  chan struct{}
	doneCh  chan struct{}

	// Probe outage tracking (protected by mu).
	fails int
	down  bool
}

// rssHandle tracks one active command registered with an rssMonitor.
type rssHandle struct {
	mon    *rssMonitor
	cmd    *exec.Cmd
	pgid   int
	cap    int64
	peak   int64
	killed bool
}

func newRSSMonitor() *rssMonitor {
	return &rssMonitor{watches: make(map[*rssHandle]struct{})}
}

// watch registers a started cmd with its memory cap and ensures the shared
// ticker goroutine is running.
func (m *rssMonitor) watch(cmd *exec.Cmd, rssCap int64) *rssHandle {
	h := &rssHandle{
		mon:  m,
		cmd:  cmd,
		pgid: cmd.Process.Pid,
		cap:  rssCap,
	}
	m.mu.Lock()
	if m.watches == nil {
		m.watches = make(map[*rssHandle]struct{})
	}
	m.watches[h] = struct{}{}
	if m.stopCh == nil {
		m.stopCh = make(chan struct{})
		m.doneCh = make(chan struct{})
		go m.loop(m.stopCh, m.doneCh)
	}
	m.mu.Unlock()
	return h
}

// stop unregisters h, stops the background ticker if no watches remain (waiting
// for it to exit so no goroutine or callback outlives the run), and returns
// whether the monitor killed the group along with its observed peak bytes.
func (h *rssHandle) stop() (killed bool, peak int64) {
	if h == nil {
		return false, 0
	}
	m := h.mon
	m.mu.Lock()
	delete(m.watches, h)
	var doneCh chan struct{}
	if len(m.watches) == 0 && m.stopCh != nil {
		close(m.stopCh)
		doneCh = m.doneCh
		m.stopCh = nil
		m.doneCh = nil
	}
	killed, peak = h.killed, h.peak
	m.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
	return killed, peak
}

func (m *rssMonitor) loop(stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)
	t := time.NewTicker(monitorPollInterval)
	defer t.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-t.C:
			m.tick()
		}
	}
}

// tick scans the process table once for all currently watched pgids, updates
// peaks, kills groups over their cap, and tracks probe health (issue #107).
func (m *rssMonitor) tick() {
	watched := m.snapshotWatched()
	if watched == nil {
		return
	}

	table, err := scanGroupRSSFunc(watched)

	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.recordProbeFailure(err)
		return
	}

	anySuccess, anyMissingAlive := m.applyRSSSample(watched, table)
	if anySuccess {
		m.fails = 0
		if m.down {
			m.down = false
			fmt.Fprintln(os.Stderr, "gomutants: can read mutant memory again, so the per-mutant RSS cap is back on")
		}
	} else if anyMissingAlive {
		m.recordProbeFailure(errGroupNotListed)
	}
}

func (m *rssMonitor) snapshotWatched() map[int]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.watches) == 0 {
		return nil
	}
	watched := make(map[int]bool, len(m.watches))
	for h := range m.watches {
		watched[h.pgid] = true
	}
	return watched
}

func (m *rssMonitor) applyRSSSample(watched map[int]bool, table map[int]int64) (anySuccess, anyMissingAlive bool) {
	for h := range m.watches {
		if !watched[h.pgid] {
			continue // registered after this tick's scan started
		}
		if rss, ok := table[h.pgid]; ok {
			anySuccess = true
			h.recordRSS(rss)
			continue
		}
		if groupAlive(h.pgid) {
			anyMissingAlive = true
		}
	}
	return anySuccess, anyMissingAlive
}

func (h *rssHandle) recordRSS(rss int64) {
	h.peak = max(h.peak, rss)
	if rss > h.cap && !h.killed {
		h.killed = true
		_ = killCmdFunc(h.cmd)
	}
}

func (m *rssMonitor) recordProbeFailure(err error) {
	m.fails++
	if m.fails >= rssProbeOutageAfter && !m.down {
		m.down = true
		fmt.Fprintf(os.Stderr, "gomutants: can't read mutant memory, so the per-mutant RSS cap is off until it can: %v\n", err)
	}
}

// groupAlive reports whether any process is still in process group pgid.
func groupAlive(pgid int) bool {
	// gomutants:disable-next-line INTEGER_DECREMENT reason="signal -1 returns EINVAL for a live group (also != ESRCH), and ESRCH for an empty group"
	return syscall.Kill(-pgid, 0) != syscall.ESRCH
}
