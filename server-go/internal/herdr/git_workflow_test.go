package herdr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/gitprefs"
)

func TestGitWorkflowMakeWorktree(t *testing.T) {
	g := newFolderRig(t)
	api := filepath.Join(g.shop, "api")
	g.git(api, "commit", "--allow-empty", "-m", "fork dev")
	g.git(g.root, "init", "--bare", "-b", "main", "fork.git")
	g.git(api, "remote", "add", "fork", filepath.Join(g.root, "fork.git"))
	g.git(api, "push", "fork", "main:dev")
	g.git(api, "commit", "--allow-empty", "-m", "local")
	p := gitprefs.Prefs{Remote: "fork", BaseBranch: "dev", BranchPrefix: "dev's/"}
	for _, c := range []struct{ dir, name, want string }{
		{api, "red-fox", "fork dev"}, {g.shop, "blue-bird", "fork dev"},
	} {
		wt, err := MakeWorktree(MakeWorktreeOptions{Cwd: c.dir, Names: []string{c.name}, Git: p})
		if err != nil {
			t.Fatal(err)
		}
		if wt.Branch != "dev's/"+c.name || filepath.Base(wt.Path) != c.name {
			t.Fatalf("branch or directory: %+v", wt)
		}
		dir := wt.Path
		if c.dir == g.shop {
			if got := g.on(filepath.Join(dir, "web")); got != wt.Branch {
				t.Fatalf("web: %s", got)
			}
			dir = filepath.Join(dir, "api")
		}
		if g.on(dir) != wt.Branch || strings.TrimSpace(g.git(dir, "log", "-1", "--format=%s")) != c.want {
			t.Fatalf("wrong branch or base: %+v", wt)
		}
	}
}

func TestGitWorkflowFolderRollback(t *testing.T) {
	g := newFolderRig(t)
	// The hook leaves an independent, unchecked-out ref in the failing repo.
	// Only the other repo reported a successful worktree add.
	hook := filepath.Join(g.shop, "web", ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ngit -c core.hooksPath=/dev/null checkout -q --detach\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := MakeWorktree(MakeWorktreeOptions{Cwd: g.shop, Names: []string{"red-fox"}, Git: gitprefs.Prefs{BranchPrefix: "team/"}})
	if err == nil || !strings.Contains(err.Error(), "web:") {
		t.Fatalf("failed checkout: %v", err)
	}
	for repo, want := range map[string]string{"api": "", "web": "refs/heads/team/red-fox"} {
		got := g.git(filepath.Join(g.shop, repo), "for-each-ref", "--format=%(refname)", "refs/heads/team")
		if strings.TrimSpace(got) != want {
			t.Errorf("%s after rollback: %q, want %q", repo, got, want)
		}
	}
}
