//go:build !windows

package workspaces

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/routetest"
)

func TestGitWorkflowStopGroupReturnsEarly(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "10")
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	start := time.Now()
	stopGroup(cmd.Process.Pid, 5*time.Second)
	if err := <-waited; time.Since(start) > 3*time.Second || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
		t.Fatalf("expected prompt SIGTERM, got %v after %v", err, time.Since(start))
	}
}

func TestGitWorkflowRetryTimeout(t *testing.T) {
	repo, _, r := workflowRepo(t)
	alias := "alias.finished=!echo done; sleep 3 & exit 0"
	if out, err := (&git{cwd: repo}).runTimeout(500*time.Millisecond, "-c", alias, "finished"); err != nil || out != "done\n" {
		t.Fatalf("completed Git command: %q, %v", out, err)
	}
	bare := workflowRemote(t, repo, "origin")
	before := gitAt(t, bare, "rev-parse", "main")
	gitAt(t, repo, "commit", "--allow-empty", "-m", "local")
	// The hook needs time to clean up. Its child ignores TERM and holds no pipes.
	const hook = `#!/bin/sh
trap 'sleep 0.1; echo $child >cleanup; exit 1' TERM
(trap '' TERM; exec sleep 52) >/dev/null 2>&1 &
child=$!
wait
`
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out := routetest.Obj(t, r, "POST", workflowGit+"push", `{"retry":true,"remote":"origin","branch":"refs/heads/main"}`, 500)
	if took := time.Since(start); took < 45*time.Second || took > 50*time.Second || !strings.Contains(out.String(), "timed out") {
		t.Fatalf("retry took %v: %s", took, out)
	}
	data, _ := os.ReadFile(filepath.Join(bare, "cleanup"))
	var pid int
	if _, err := fmt.Sscan(string(data), &pid); err != nil || pid <= 1 || gitAt(t, bare, "rev-parse", "main") != before {
		t.Fatal("hook did not clean up or retry advanced the branch")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return
		}
	}
	t.Fatal("Git helper survived the timeout")
}
