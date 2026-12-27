//go:build windows

package workspaces

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// shellCommand is spawn(line, {shell: true}) on Windows:
// %ComSpec% /d /s /c "line".
func shellCommand(line string) *exec.Cmd {
	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = "cmd.exe"
	}
	cmd := exec.Command(shell)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: shell + ` /d /s /c "` + line + `"`}
	return cmd
}

func setProcessGroup(cmd *exec.Cmd) {}

// killGroup is taskkill /pid N /f /t: the whole tree.
func killGroup(pid int) {
	_ = exec.Command("taskkill", "/pid", strconv.Itoa(pid), "/f", "/t").Run()
}

// stopGroup needs no grace: killGroup already forces the whole tree.
func stopGroup(pid int, _ time.Duration) { killGroup(pid) }
