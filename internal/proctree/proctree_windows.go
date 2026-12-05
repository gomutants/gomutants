//go:build windows

package proctree

import (
	"os/exec"
	"syscall"
)

// killTreeOnCancel isolates cmd into a new Windows process group so parent
// console-control events don't tear it down prematurely. Cancellation kills
// cmd alone (exec's default); WaitDelay still bounds pipe drain.
func killTreeOnCancel(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

// Kill terminates cmd directly on Windows.
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
