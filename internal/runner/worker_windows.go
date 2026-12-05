//go:build windows

package runner

import "os/exec"

// rssMonitor is a no-op on Windows: runaway mutants are bounded by the
// per-mutant context timeout.
type rssMonitor struct{}

type rssHandle struct{}

func newRSSMonitor() *rssMonitor                      { return &rssMonitor{} }
func (*rssMonitor) watch(*exec.Cmd, int64) *rssHandle { return nil }
func (*rssHandle) stop() (bool, int64)                { return false, 0 }
