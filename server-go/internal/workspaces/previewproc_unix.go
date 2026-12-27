//go:build !windows

package workspaces

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// shellCommand is spawn(line, {shell: true}): /bin/sh -c line.
func shellCommand(line string) *exec.Cmd { return exec.Command("/bin/sh", "-c", line) }

// setProcessGroup is {detached: true}: the server leads its own group, so
// a stop reaches what it spawned.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killGroup is process.kill(-pid, 'SIGTERM'), guarded against <= 1 or own pgid.
func killGroup(pid int) {
	if pid <= 1 || pid == syscall.Getpgrp() {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
}

// stopGroup ends the group a command leads (setProcessGroup): SIGTERM lets
// git remove its lock files, SIGKILL takes what is left after grace.
func stopGroup(pid int, grace time.Duration) {
	if pid <= 1 || pid == syscall.Getpgrp() {
		return
	}
	killGroup(pid)
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		// Another process can get the number of a group that is gone.
		if errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			return
		}
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
