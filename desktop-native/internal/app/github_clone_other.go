//go:build !unix

package app

import (
	"os/exec"
	"runtime"
)

func githubCloneProcessTree(cmd *exec.Cmd) {
	if runtime.GOOS != "windows" { // The web build has no local Git.
		return
	}
	cmd.Cancel = func() error {
		kill := exec.Command("taskkill.exe", "/T", "/F", "/PID", itoa(cmd.Process.Pid))
		gd1HideConsole(kill)
		if kill.Run() != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
