//go:build !unix

package pipeline

import (
	"os/exec"
	"syscall"
)

// curatorSysProcAttr returns no extra attributes outside unix: the process
// group primitives the tree-wide kill relies on do not exist there.
func curatorSysProcAttr() *syscall.SysProcAttr {
	return nil
}

// killCuratorProcessTree kills the direct child only. Without process groups
// this is best effort: descendants that outlive the child are not covered.
func killCuratorProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
