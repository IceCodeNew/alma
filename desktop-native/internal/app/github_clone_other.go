//go:build !unix

package app

import (
	"os/exec"
	"runtime"
	"strconv"
)

func githubCloneProcessTree(cmd *exec.Cmd) {
	if runtime.GOOS != "windows" { // The web build has no local Git.
		return
	}
	gd1HideConsole(cmd)
	cmd.Cancel = func() error {
		kill := exec.Command("taskkill.exe", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		gd1HideConsole(kill)
		if err := kill.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
