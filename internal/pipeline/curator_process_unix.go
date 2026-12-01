//go:build unix

package pipeline

import (
	"os/exec"
	"syscall"
)

// curatorSysProcAttr puts the curator shell into its own process group, so a
// group-wide kill reaps every descendant the command spawned without ever
// touching the worker itself.
func curatorSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killCuratorProcessTree kills the curator's whole process group. The shell is
// the group leader (Setpgid), so the negated pid addresses sh and every child
// it spawned; a group that is already gone reports ESRCH and is not an error.
func killCuratorProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}
