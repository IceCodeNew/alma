package workspaces

import (
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
)

// TestMain lets the test binary stand in for gh and git (G309): copied
// into a temp folder under those names, it answers the PR routes' calls
// without a shell and without the real tools.
func TestMain(m *testing.M) {
	if logPath := os.Getenv("ALMA_G309_FAKE"); logPath != "" {
		os.Exit(g309Fake(logPath))
	}
	os.Exit(m.Run())
}

func g309Fake(logPath string) int {
	cwd, _ := os.Getwd()
	args := os.Args[1:]
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 3
	}
	_, _ = io.WriteString(f, cwd+"|"+os.Args[0]+"|"+strings.Join(args, " ")+"\n")
	f.Close()
	const view = `{"number":7,"url":"https://example.invalid/o/r/pull/7","state":"OPEN","headRefName":"feat/x","baseRefName":"main","statusCheckRollup":[]}`
	switch {
	case len(args) > 2 && args[0] == "pr" && args[1] == "view":
		_, _ = io.WriteString(os.Stdout, view+"\n")
	case len(args) > 1 && args[0] == "pr" && (args[1] == "merge" || args[1] == "close" || args[1] == "checkout"):
	case len(args) > 1 && args[0] == "pr" && args[1] == "create":
		_, _ = io.WriteString(os.Stdout, "https://example.invalid/o/r/pull/7\n")
	case len(args) > 0 && args[0] == "rev-list":
		_, _ = io.WriteString(os.Stdout, "0\n")
	default:
		_, _ = io.WriteString(os.Stderr, "unexpected")
		return 1
	}
	return 0
}

// g309Tool puts a copy of the test binary at dir/name (+ .exe on Windows).
func g309Tool(t *testing.T, dir, name string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(dir, name)
	// A link would share the running test binary's file, which Windows
	// will not delete while it runs: a copy there.
	if runtime.GOOS != "windows" && os.Link(self, p) == nil {
		return p
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// G309: the workspace PR routes run in Go on Windows too, finding gh and
// git as libuv does. Every OS runs it with the fake tools on PATH.
func TestG309PRRoutes(t *testing.T) {
	if _, set := os.LookupEnv("NoDefaultCurrentDirectoryInExePath"); set {
		t.Skip("cwd search turned off")
	}
	bin, wsDir := t.TempDir(), t.TempDir()
	ghExe, gitExe := g309Tool(t, bin, "gh"), g309Tool(t, bin, "git")
	logPath := filepath.Join(t.TempDir(), "calls")
	t.Setenv("ALMA_G309_FAKE", logPath)
	t.Setenv("PATH", bin)
	t.Setenv("ALMA_NODE_WIN_GH", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	db := prCheckoutDB(t)
	if _, err := db.Exec(`INSERT INTO workspaces (id, path, name, show_in_list, is_worktree, worktree_branch, pr_number, pr_state, created_at, updated_at) VALUES ('w', ?, 'P', 1, 1, 'feat/x', 7, 'DRAFT', 'c', 'u')`, wsDir); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: func() *sql.DB { return db }}
	r := router.New("")
	s.Register(r)
	calls := func() []string {
		b, _ := os.ReadFile(logPath)
		_ = os.Remove(logPath)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	same := func(a, b string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	realWS, err := filepath.EvalSymlinks(wsDir) // the child's Getwd
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, got []string, want ...[2]string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: calls %q", what, got)
		}
		for i, w := range want {
			f := strings.SplitN(got[i], "|", 3)
			if len(f) != 3 || !same(f[0], realWS) || f[1] != w[0] || f[2] != w[1] {
				t.Fatalf("%s: call %d = %q, want %q in %s", what, i, got[i], w, wsDir)
			}
		}
	}
	view := "pr view 7 --json " + prFields

	// The stored PR's status: gh in the workspace folder, the new state kept.
	o := routetest.Obj(t, r, http.MethodGet, "/api/workspaces/w/github/pr", "", 200)
	if o.Val("state") != "OPEN" {
		t.Fatalf("pr: %v", o)
	}
	check("pr", calls(), [2]string{ghExe, view})
	if _, _, _, _, _, _, state, _, _ := prRow(t, db, "w"); state != "OPEN" {
		t.Fatalf("state: %v", state)
	}

	routetest.Obj(t, r, http.MethodGet, "/api/workspaces/w/github/pr/refresh", "", 200)
	check("refresh", calls(), [2]string{ghExe, view})
	routetest.Obj(t, r, http.MethodGet, "/api/workspaces/w/github/pr/007", "", 200)
	check("by number", calls(), [2]string{ghExe, view})

	// Create: git config (no push remote set), git rev-list (nothing
	// unpushed), gh pr create, gh pr view.
	routetest.Obj(t, r, http.MethodPost, "/api/workspaces/w/github/pr", `{"title":"T"}`, 200)
	check("create", calls(),
		[2]string{"git", `config -z --get-regexp ^(remote\.pushdefault|branch\.feat/x\.(pushremote|merge|remote))$`},
		[2]string{gitExe, "rev-list --count origin/feat/x..feat/x"},
		[2]string{ghExe, "pr create --title T --body "},
		[2]string{ghExe, view})

	if o := routetest.Obj(t, r, http.MethodPost, "/api/workspaces/w/github/pr/merge", `{}`, 200); o.Val("success") != true {
		t.Fatalf("merge: %v", o)
	}
	check("merge", calls(), [2]string{ghExe, "pr merge 7 --squash"})
	if _, _, _, _, _, _, state, _, _ := prRow(t, db, "w"); state != "MERGED" {
		t.Fatalf("merged state: %v", state)
	}

	// libuv looks in the spawn's cwd before PATH (Windows only).
	if runtime.GOOS == "windows" {
		local := g309Tool(t, wsDir, "gh")
		routetest.Obj(t, r, http.MethodGet, "/api/workspaces/w/github/pr/refresh", "", 200)
		check("cwd first", calls(), [2]string{local, view})
		if err := os.Remove(local); err != nil {
			t.Fatal(err)
		}

		// The kill switch, and a PATH entry libuv would join with the cwd,
		// leave the routes to Node before gh runs.
		t.Setenv("ALMA_NODE_WIN_GH", "1")
		if _, err := routetest.Do(t, r, http.MethodGet, "/api/workspaces/w/github/pr/refresh", ""); !errors.Is(err, errDefer) {
			t.Fatalf("kill switch: %v", err)
		}
		t.Setenv("ALMA_NODE_WIN_GH", "")
		t.Setenv("PATH", `tools;`+bin)
		if _, err := routetest.Do(t, r, http.MethodGet, "/api/workspaces/w/github/pr/refresh", ""); !errors.Is(err, errDefer) {
			t.Fatalf("relative entry: %v", err)
		}
		if b, _ := os.ReadFile(logPath); len(b) != 0 {
			t.Fatalf("gh ran: %s", b)
		}
	}
}
