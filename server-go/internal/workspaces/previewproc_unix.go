//go:build !windows

package workspaces

import (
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
func killGroup(pid int) { stopGroup(pid, 0) }

// stopGroup sends SIGTERM and escalates to SIGKILL after grace if still alive.
func stopGroup(pid int, grace time.Duration) {
	if pid <= 1 || pid == syscall.Getpgrp() {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if grace == 0 {
		return
	}
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if syscall.Kill(-pid, 0) == syscall.ESRCH {
			return
		}
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
