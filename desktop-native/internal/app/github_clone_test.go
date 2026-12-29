package app

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestGitHubCloneSettings(t *testing.T) {
	prev := sAdvOpen
	sAdvOpen = map[string]bool{"git": true}
	t.Cleanup(func() { sAdvOpen = prev })
	sh := newSettingsHarness(t, "git", 850)
	sh.frames(40)
	check := func(want ...string) {
		t.Helper()
		if got := sh.a.githubCloneFlags(); !slices.Equal(got, want) {
			t.Fatalf("clone flags = %q, want %q", got, want)
		}
	}
	check("--single-branch", "--depth", "100", "--recurse-submodules")
	sh.clickSwitch(t, "Clone only the default branch")
	sh.waitPut(t, 1)
	sh.frames(10)
	check("--no-single-branch", "--depth", "100", "--recurse-submodules")
	fields := sh.tt.FindAll("Clone depth")
	if len(fields) < 2 {
		t.Fatal("missing clone depth field")
	}
	r := fields[len(fields)-1]
	sh.tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	sh.frames(2)
	sh.tt.Key(ui.Cmd, ui.KeyA)
	sh.tt.Type("0")
	sh.tt.Key(0, ui.KeyEnter)
	sh.waitPut(t, 2)
	sh.frames(10)
	check("--no-single-branch", "--recurse-submodules")
	sh.clickSwitch(t, "Clone all submodules, including nested ones")
	sh.waitPut(t, 3)
	sh.frames(10)
	check("--no-single-branch")
	sh.mu.Lock()
	defer sh.mu.Unlock()
	reloaded := &App{settingsTree: sh.puts[len(sh.puts)-1]}
	if got := reloaded.githubCloneFlags(); !slices.Equal(got, []string{"--no-single-branch"}) {
		t.Fatalf("flags after loading saved settings: %q", got)
	}
}

func TestGitHubCloneProtectsDestination(t *testing.T) {
	parent := t.TempDir()
	for _, repo := range []string{"../repo", "owner/..", "owner/.git", "owner/a/b", `owner/a\b`, "https://github.com/user/repo"} {
		if got := githubDestination(parent, repo); got != "" {
			t.Errorf("accepted %q as %q", repo, got)
		}
	}
	dir := filepath.Join(parent, "project")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cloneGitHub(t.Context(), parent, "owner/project", nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing empty folder: %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("folder changed: %v, %v", files, err)
	}
}

// Route only this test's Git traffic to local repositories. file:// (not
// a plain path) exercises real shallow fetches, including a second branch.
func githubCloneFixture(t *testing.T) (string, func(string, ...string) string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "url.file://"+filepath.ToSlash(root)+"/.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/octocat/")
	t.Setenv("GIT_CONFIG_KEY_1", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_1", "Test")
	t.Setenv("EMAIL", "test@example.invalid")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	repos := []string{"leaf", "module", "Hello-World"}
	for i, name := range repos {
		dir := filepath.Join(root, name+".git")
		git(root, "init", "-b", "main", dir)
		if i > 0 {
			git(dir, "submodule", "add", "../"+repos[i-1]+".git", "child")
		}
		git(dir, "commit", "--allow-empty", "-m", name)
	}
	source := filepath.Join(root, "Hello-World.git")
	git(source, "branch", "other")
	for range 100 {
		git(source, "commit", "--allow-empty", "-m", "history")
	}
	parent := filepath.Join(root, "Projects & docs")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	return parent, git
}

func TestGitHubCloneFromPicker(t *testing.T) {
	fxWithLang(t, "en")
	parent, git := githubCloneFixture(t)
	dir := filepath.Join(parent, "Hello-World")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/workspaces" {
			var body map[string]string
			if err := json.UnmarshalRead(r.Body, &body); err != nil || body["path"] != dir || body["name"] != "Hello-World" {
				t.Errorf("register workspace: %v, %v", body, err)
			}
			w.Write([]byte(`{"id":"cloned"}`))
			return
		}
		w.Write([]byte(`[]`))
	}))
	defer server.Close()
	a := New()
	defer a.Close()
	a.client = api.NewClient(server.URL)
	updates := make(chan func(), 32)
	a.post = func(fn func()) { updates <- fn }
	a.cmpWs().clone = &githubPicker{repos: []string{"octocat/Spoon-Knife", "octocat/Hello-World"}, parent: parent, cancel: func() {}}
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) { a.githubDialog(c, p, "") }, 720, 560)
	frames := func() {
		for range 8 {
			tt.Advance(50 * time.Millisecond)
			tt.Frame()
		}
	}
	frames()
	if err := tt.Click("Search repositories…"); err != nil {
		t.Fatal(err)
	}
	tt.Type("hello")
	frames()
	if tt.HasText("octocat/Spoon-Knife") {
		t.Fatal("search kept an unrelated repository")
	}
	if err := tt.Click("octocat/Hello-World"); err != nil {
		t.Fatal(err)
	}
	frames()
	if !tt.HasText(dir) {
		t.Fatalf("missing destination %q: %v", dir, tt.Texts())
	}
	if err := tt.Click("Clone"); err != nil {
		t.Fatal(err)
	}
	frames()
	deadline := time.After(15 * time.Second)
	for a.cmpWsSelection("").id != "cloned" {
		select {
		case update := <-updates:
			update()
			frames()
		case <-deadline:
			t.Fatalf("project not selected: %v", tt.Texts())
		}
	}
	if got := git(dir, "rev-list", "--count", "HEAD"); got != "100" {
		t.Errorf("default history: %s commits", got)
	}
	if got := git(dir, "branch", "-r"); strings.Contains(got, "origin/other") {
		t.Errorf("unexpected branch: %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "child", "child", ".git")); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubCloneAllBranches(t *testing.T) {
	_, git := githubCloneFixture(t)
	a := &App{}
	for _, tc := range []struct {
		depth int
		count string
	}{{3, "3"}, {0, "101"}} {
		a.settingsTree = map[string]any{"git": map[string]any{"cloneSingleBranch": false, "cloneDepth": tc.depth, "cloneRecurseSubmodules": false}}
		other := t.TempDir()
		if err := cloneGitHub(t.Context(), other, "octocat/Hello-World", a.githubCloneFlags()); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(other, "Hello-World")
		if got := git(path, "rev-list", "--count", "HEAD"); got != tc.count {
			t.Errorf("depth %d: %s commits", tc.depth, got)
		}
		if got := git(path, "branch", "-r"); !strings.Contains(got, "origin/other") {
			t.Errorf("missing second branch: %s", got)
		}
		if _, err := os.Stat(filepath.Join(path, "child", ".git")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected uninitialized submodule, got %v", err)
		}
	}
}
