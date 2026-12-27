//go:build !windows

package workspaces

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/routetest"
)

// Git can exit before a helper closes its inherited output pipes.
func TestGitWorkflowExitBeforeTimeout(t *testing.T) {
	repo, _, _ := workflowRepo(t)
	out, err := (&git{cwd: repo}).runTimeout(500*time.Millisecond, "-c", "alias.finished=!echo done; sleep 3 & exit 0", "finished")
	if err != nil || out != "done\n" {
		t.Fatalf("completed Git command: %q, %v", out, err)
	}
}

// Git removes its lock files on SIGTERM. A lock left behind fails the next commit.
func TestGitWorkflowTimeoutLetsGitCleanUp(t *testing.T) {
	repo, _, _ := workflowRepo(t)
	alias := "alias.locked=!trap 'sleep 0.1; rm lock; exit 1' TERM; touch lock; sleep 5 & wait"
	if _, err := (&git{cwd: repo}).runTimeout(500*time.Millisecond, "-c", alias, "locked"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lock file is still there: %v", err)
	}
}

// Another process can get the number of a group that is gone, so stopGroup must
// not wait out the grace and signal it again.
func TestGitWorkflowStopGroupReturnsEarly(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "10")
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The group is gone only once its leader is reaped.
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	start := time.Now()
	stopGroup(cmd.Process.Pid, 5*time.Second)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("stopGroup took %v for a group that was gone", took)
	}
	err := <-waited
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("sleep was not stopped: %v", err)
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGTERM {
		t.Errorf("sleep ended with %v, want SIGTERM", err)
	}
}

func TestGitWorkflowTimeoutStopsHelpers(t *testing.T) {
	repo, _, _ := workflowRepo(t)
	// The child ignores TERM and cannot keep Wait blocked via inherited pipes.
	alias := "alias.stuck=!trap '' TERM; sleep 5 >/dev/null 2>&1 & echo $! >child.pid; wait"
	_, err := (&git{cwd: repo}).runTimeout(500*time.Millisecond, "-c", alias, "stuck")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
	wantGitHelperStopped(t, repo)
}

func TestGitWorkflowRetryTimeout(t *testing.T) {
	repo, _, r := workflowRepo(t)
	bare := workflowRemote(t, repo, "origin")
	before := gitAt(t, bare, "rev-parse", "main")
	gitAt(t, repo, "commit", "--allow-empty", "-m", "local")
	// Without the retry deadline this hook finishes and the push succeeds.
	hook := "#!/bin/sh\ntrap '' TERM\necho $$ >child.pid\nexec sleep 52\n"
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	w, err := routetest.Do(t, r, "POST", workflowGit+"push", `{"retry":true,"remote":"origin","branch":"refs/heads/main"}`)
	took := time.Since(start)
	if err != nil || w.Code != 500 || !strings.Contains(w.Body.String(), "timed out") || took < 45*time.Second || took > 50*time.Second {
		t.Errorf("retry took %v: %d %s, %v", took, w.Code, w.Body, err)
	}
	if gitAt(t, bare, "rev-parse", "main") != before {
		t.Error("the retry advanced the remote branch")
	}
	wantGitHelperStopped(t, bare)
}

func wantGitHelperStopped(t *testing.T, repo string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatal("invalid child pid")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Git helper survived the timeout")
}
