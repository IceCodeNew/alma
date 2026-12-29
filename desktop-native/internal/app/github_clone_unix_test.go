//go:build unix

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestGitHubCloneShortPath(t *testing.T) {
	parent, _ := githubCloneFixture(t, 0)
	short := t.TempDir()
	t.Setenv("PATH", short)
	if err := cloneGitHub(t.Context(), parent, "octocat/Hello-World", []string{"--recurse-submodules"}); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PATH") != short {
		t.Fatal("cloning changed the app's PATH")
	}
}

func TestGitHubCloneCancelSubmodule(t *testing.T) {
	parent, _ := githubCloneFixture(t, 0)
	hooks := t.TempDir()
	pidFile := filepath.Join(hooks, "pid")
	t.Setenv("GIT_CONFIG_COUNT", "3")
	t.Setenv("GIT_CONFIG_KEY_2", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_2", hooks)
	t.Setenv("HOOK_PID", pidFile)
	// Block a descendant of git submodule update, not the top-level clone.
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(`#!/bin/sh
case "$PWD" in
  */child/child) echo $$ > "$HOOK_PID"; exec sleep 15 ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cloneGitHub(ctx, parent, "octocat/Hello-World", []string{"--recurse-submodules"}) }()
	var pid int
	waitFor(t, "nested checkout hook", func() bool {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid > 0 && syscall.Kill(pid, 0) == nil
	})
	cancel()
	if err := <-done; err == nil {
		t.Fatal("canceled clone succeeded")
	}
	waitFor(t, "nested checkout hook to exit", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}
