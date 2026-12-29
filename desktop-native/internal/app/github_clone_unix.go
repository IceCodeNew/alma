//go:build unix

package app

import (
	"os/exec"
	"syscall"
)

// Recursive clones run separate Git processes for nested checkouts.
func githubCloneProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
