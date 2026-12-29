package app

import (
	"context"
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
func githubCloneFixture(t *testing.T, history int) (string, func(string, ...string) string) {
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
	for range history {
		git(source, "commit", "--allow-empty", "-m", "history")
	}
	parent := filepath.Join(root, "Projects & docs")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	return parent, git
}

func githubClonePicker(t *testing.T, parent string) (*App, <-chan func()) {
	t.Helper()
	fxWithLang(t, "en")
	a := New()
	t.Cleanup(a.Close)
	updates := make(chan func(), 8)
	a.post = func(fn func()) { updates <- fn }
	ctx, cancel := context.WithCancel(a.ctx)
	t.Cleanup(cancel)
	a.cmpWs().clone = &githubPicker{parent: parent, ctx: ctx, cancel: cancel}
	return a, updates
}

func TestGitHubCloneSplitMenu(t *testing.T) {
	fxWithLang(t, "en")
	a := New()
	defer a.Close()
	a.cmpInit()
	a.current = "main"
	p := theme.Light()
	busy := false
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Gap(400).Children(func() {
			a.cmpWorkspace(c.Key("main"), p, "main", false)
			a.cmpWorkspace(c.Key("side"), p, "side", busy)
		})
	}, 800, 600)
	frames := func() {
		for range 6 {
			tt.Advance(50 * time.Millisecond)
			tt.Frame()
		}
	}
	frames()
	buttons := tt.FindAll("Select project")
	if len(buttons) != 2 {
		t.Fatalf("project triggers: %v", buttons)
	}
	left := buttons[0]
	tt.ClickAt(left.X+left.W/2, left.Y+left.H/2)
	frames()
	const action = "Select GitHub repository…"
	// FindAll returns both the button and its text. Both belong on the left.
	for _, r := range tt.FindAll(action) {
		if r.X >= buttons[1].X {
			t.Fatal("GitHub action opened in the other pane too")
		}
	}
	busy = true
	frames()
	if !tt.HasText(action) {
		t.Fatal("a busy sibling closed the project menu")
	}
}

func TestGitHubCloneFromPicker(t *testing.T) {
	parent, git := githubCloneFixture(t, 100)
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
	a, updates := githubClonePicker(t, parent)
	a.client = api.NewClient(server.URL)
	a.cmpWs().clone.repos = []string{"octocat/Spoon-Knife", "octocat/Hello-World"}
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) { a.rcOverlays(c, p) }, 720, 560)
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

func TestGitHubCloneRegisterFirstProject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			w.Write([]byte(`{"id":"first"}`))
		case http.MethodPut:
			var patch map[string]string
			if err := json.UnmarshalRead(r.Body, &patch); err != nil || r.URL.Path != "/api/threads/chat" || patch["workspaceId"] != "first" {
				t.Errorf("unexpected thread update: %s %v %v", r.URL, patch, err)
			}
			w.Write([]byte(`{"id":"chat","workspaceId":"first"}`))
		default:
			w.Write([]byte(`[]`))
		}
	}))
	defer server.Close()
	for _, view := range []string{"chat", "split", "team"} {
		t.Run(view, func(t *testing.T) {
			a := New()
			defer a.Close()
			a.client = api.NewClient(server.URL)
			data := &api.ThreadWithMessages{Thread: api.Thread{ID: "chat"}, Messages: []api.Message{{ID: "sent"}}}
			a.states["chat"] = &threadState{id: "chat", data: data}
			updates := make(chan func(), 8)
			a.post = func(fn func()) { updates <- fn }
			a.current = "chat"
			var pane *cvSplitPane
			switch view {
			case "split":
				a.current = "main"
				pane = a.cvSplitPaneOf("chat")
			case "team":
				a.current, a.cv.page = "", "/team"
				cvTeamStates[a] = &cvTeamState{}
				defer delete(cvTeamStates, a)
				pane = &cvTeamStates[a].pane.pc
			}
			// A secondary chat is current only while its pane renders.
			pick := func() {
				if pane == nil {
					a.cmpWsRegister(a.ctx, "chat")(t.TempDir())
					return
				}
				if view == "team" {
					cvTeamStates[a].pane.thread = "chat"
				} else {
					a.cvs.trees = cvSplitInsert(nil, "main", "chat", "right")
				}
				a.routed = a.current
				a.cvSplitSwap(pane, "chat")
				register := a.cmpWsRegister(a.ctx, "chat")
				a.cvSplitSwap(pane, a.routed)
				a.routed = ""
				register(t.TempDir())
			}
			if pane != nil {
				pick()
				if view == "team" {
					cvTeamStates[a].pane.thread = "other"
				} else {
					a.cvs.trees = cvSplitRemove(a.cvs.trees, "chat")
				}
				(<-updates)()
				if a.cmpWs().byID["first"] != nil || a.cmpWs().picking {
					t.Fatal("a closed pane accepted the registration or left the picker busy")
				}
				pick()
				// Both cvSplitLeaf and cvTeamPaneChat raise the fence on re-entry.
				a.states["chat"].raiseEntryFence()
				(<-updates)()
				if a.cmpWs().byID["first"] != nil {
					t.Fatal("reopening the pane revived a stale registration")
				}
			}
			pick()
			waitFor(t, "first project in the chat", func() bool {
				select {
				case update := <-updates:
					update()
				default:
				}
				return a.cmpWsSelection("chat").id == "first"
			})
			if a.cmpWsSelection("main").id != "" || len(data.Messages) != 1 || data.Messages[0].ID != "sent" {
				t.Fatal("binding the folder changed another chat or message history")
			}
		})
	}
}

func TestGitHubCloneStaleRegistration(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":"Workspace with this path already exists"}`))
			return
		}
		json.MarshalWrite(w, []api.CmpWorkspace{
			{ID: "remote", Path: dir, RemoteHostID: new("other-host")},
			{ID: "existing", Path: dir},
		})
	}))
	defer server.Close()
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "prefs.json"))
	for _, tc := range []struct{ chat, project, want string }{
		{"", "", "existing"}, {"other", "", ""}, {"back", "", ""}, {"computer", "", ""}, {"", "newer", "newer"},
	} {
		a := New()
		t.Cleanup(a.Close)
		a.client = api.NewClient(server.URL)
		updates := make(chan func(), 8)
		a.post = func(fn func()) { updates <- fn }
		register := a.cmpWsRegister(a.ctx, "")
		register(dir)
		switch tc.chat {
		case "computer":
			a.rcCommit("other-host")
			a.rcCommit("")
		case "back":
			a.current = "other"
			a.openThread("")
		default:
			a.current = tc.chat
		}
		if tc.project != "" {
			a.cmpWsPatch("", map[string]any{"workspaceId": tc.project})
		}
		(<-updates)()
		if got := a.cmpWsSelection("").id; got != tc.want || a.cmpWs().picking {
			t.Errorf("chat %q, project %q: got %q, want %q", tc.chat, tc.project, got, tc.want)
		}
	}
}

func TestGitHubCloneCancelRegistration(t *testing.T) {
	parent, _ := githubCloneFixture(t, 0)
	registered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/workspaces" {
			close(registered)
		}
		w.Write([]byte(`{"id":"late"}`))
	}))
	defer server.Close()
	a, updates := githubClonePicker(t, parent)
	a.client = api.NewClient(server.URL)
	b := a.cmpWs().clone
	b.repo = "octocat/Hello-World"
	dir := filepath.Join(parent, "Hello-World")
	a.startGitHubClone(b, dir)
	// Cancel after the server has replied, before the UI applies its response.
	select {
	case <-registered:
	case <-time.After(15 * time.Second):
		t.Fatal("clone did not reach workspace registration")
	}
	waitFor(t, "registration result", func() bool { return len(updates) > 0 })
	// The window must still offer Cancel when the originating pane isn't drawn.
	tt := ui.NewTester(func(c *ui.Context) { a.rcOverlays(c, theme.Light()) }, 720, 560)
	for range 8 {
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	(<-updates)()
	if a.cmpWsSelection("").id != "" || a.cmpWs().picking || a.cmpWs().clone != nil {
		t.Fatalf("canceled registration selected %q or left picker busy", a.cmpWsSelection("").id)
	}
	if _, err := os.Stat(filepath.Join(dir, "child", "child", ".git")); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubCloneIncompleteCheckout(t *testing.T) {
	parent, _ := githubCloneFixture(t, 0)
	leaf := filepath.Join(filepath.Dir(parent), "leaf.git")
	if err := os.Rename(leaf, leaf+".offline"); err != nil {
		t.Fatal(err)
	}
	a, updates := githubClonePicker(t, parent)
	b := a.cmpWs().clone
	b.repo = "octocat/Hello-World"
	dir := filepath.Join(parent, "Hello-World")
	a.startGitHubClone(b, dir)
	waitFor(t, "nested checkout failure", func() bool { return len(updates) > 0 })
	(<-updates)()
	if b.busy || a.cmpWs().picking || !strings.Contains(b.err, "another parent folder") {
		t.Fatalf("no recovery instructions: %q", b.err)
	}
	if err := cloneGitHub(t.Context(), parent, b.repo, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("retry overwrote partial checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "child", ".git")); err != nil {
		t.Fatal(err)
	}
	if err := cloneGitHub(t.Context(), t.TempDir(), b.repo, []string{"--no-recurse-submodules"}); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubCloneAllBranches(t *testing.T) {
	_, git := githubCloneFixture(t, 100)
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
