package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGitHubClone(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url.file://"+filepath.ToSlash(root)+"/.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/octocat/")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	repos := []string{"leaf.git", "module.git", "project.git"}
	for i, name := range repos {
		dir := filepath.Join(root, name)
		git(root, "init", "-b", "main", dir)
		if i > 0 {
			git(dir, "submodule", "add", "../"+repos[i-1], "child")
		}
		git(dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", name)
	}
	git(filepath.Join(root, "project.git"), "branch", "other")
	full := map[string]any{"git": map[string]any{"cloneDepth": 0, "cloneSingleBranch": false, "cloneRecurseSubmodules": false}}
	for _, defaults := range []bool{true, false} {
		a := &App{settingsTree: m2If(defaults, nil, full)}
		parent := t.TempDir()
		want := m2If(defaults, []string{"--single-branch", "--depth", "100", "--recurse-submodules"}, []string{"--no-single-branch"})
		if !slices.Equal(a.githubCloneFlags(), want) {
			t.Fatalf("flags: %v, want %v", a.githubCloneFlags(), want)
		}
		if err := cloneGitHub(t.Context(), parent, "octocat/project", a.githubCloneFlags()); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(parent, "project")
		if got := git(dir, "branch", "-r"); strings.Contains(got, "origin/other") == defaults {
			t.Errorf("defaults=%t: %s", defaults, got)
		}
		_, err := os.Stat(filepath.Join(dir, "child", "child", ".git"))
		if defaults && err != nil || !defaults && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("defaults=%t: nested submodule: %v", defaults, err)
		}
		if err := cloneGitHub(t.Context(), parent, "octocat/project", nil); !errors.Is(err, os.ErrExist) {
			t.Errorf("existing destination: %v", err)
		}
	}
}

func TestGitHubCloneRegistration(t *testing.T) {
	a := New()
	defer a.Close()
	mvNewServer(t, a, nil)
	updates := t3p3Posted(a)
	dir := t.TempDir()
	for _, action := range []string{"cancel", "return", "select"} {
		ctx, cancel := context.WithCancel(a.ctx)
		register := a.cmpWsRegister(ctx, "")
		switch action {
		case "cancel":
			cancel()
		case "return":
			a.current = "other"
			a.openThread("")
		}
		register(dir)
		t3p3Drain(t, updates)
		cancel()
		want := m2If(action == "select", "ws-new", "")
		if got := a.cmpWsSelection("").id; got != want || a.cmpWs().picking {
			t.Errorf("%s: selected %q, busy=%t", action, got, a.cmpWs().picking)
		}
	}
}
