//go:build !windows

package proctree

import (
	"os/exec"
	"syscall"
)

// syscallKillFunc is the kill Kill sends the group; a var so tests can make it fail.
var syscallKillFunc = syscall.Kill

// killTreeOnCancel starts cmd in a process group of its own and, when its
// context ends, kills the whole group rather than cmd alone, so a process
// cmd started can't outlive it.
func killTreeOnCancel(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return Kill(cmd) }
}

// Kill sends SIGKILL to cmd's entire process group, falling back to killing
// cmd alone when the group cannot be signalled (e.g. on macOS just after Start,
// before the child joins its group).
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if syscallKillFunc(-cmd.Process.Pid, syscall.SIGKILL) != nil {
		return cmd.Process.Kill()
	}
	return nil
}

// FailGroupKillForTesting makes the group kill fail, as it can on macOS just
// after Start, so Kill falls back to killing the command alone, until restore
// is called.
func FailGroupKillForTesting() (restore func()) {
	orig := syscallKillFunc
	syscallKillFunc = func(int, syscall.Signal) error { return syscall.ESRCH }
	return func() { syscallKillFunc = orig }
}
