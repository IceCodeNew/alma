package workspaces

import (
	"database/sql"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
)

// A rebase that stops in a worktree, whose .git is a file, is reported and can
// be continued through each conflict to its end, with no editor to open.
func TestWorktreeRebaseThroughConflicts(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	for k, v := range map[string]string{
		"HOME": root, "USERPROFILE": root, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": filepath.Join(root, "gitconfig"),
		"TERM": "dumb", "VISUAL": "", "EDITOR": "",
	} {
		t.Setenv(k, v)
	}
	// Set and then removed, so that the test's end restores it: an empty
	// GIT_EDITOR is still a choice of editor.
	t.Setenv("GIT_EDITOR", "")
	os.Unsetenv("GIT_EDITOR")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "gitconfig"), "[user]\n\tname = t\n\temail = t@example.invalid\n")
	repo, wt := filepath.Join(root, "repo"), filepath.Join(root, "wt")
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	commit := func(dir, text string) {
		t.Helper()
		write(filepath.Join(dir, "a.txt"), text)
		git(dir, "add", "a.txt")
		git(dir, "commit", "-q", "-m", text)
	}
	git(root, "init", "-q", "-b", "main", repo)
	commit(repo, "base\n")
	git(repo, "worktree", "add", "-q", "-b", "topic", wt)
	commit(repo, "main\n")
	commit(wt, "one\n")
	commit(wt, "two\n")

	db := prCheckoutDB(t)
	if _, err := db.Exec(`CREATE TABLE remote_hosts (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO workspaces (id, path, name, show_in_list, is_worktree, created_at, updated_at) VALUES ('w', ?, 'p', 1, 1, 'c', 'u')`, wt); err != nil {
		t.Fatal(err)
	}
	r := router.New("")
	(&Service{DB: func() *sql.DB { return db }}).Register(r)
	want := func(method, op, body, answer string) {
		t.Helper()
		if got := jsonx.MarshalString(routetest.Obj(t, r, method, "/api/workspaces/w/git/"+op, body, 200)); got != answer {
			t.Fatalf("%s %s = %s, want %s", method, op, got, answer)
		}
	}
	const idle = `{"inProgress":false,"progress":null}`

	want(http.MethodGet, "rebase/status", "", idle)
	want(http.MethodPost, "rebase", `{"onto":"main"}`, `{"success":false,"hasConflicts":true}`)
	want(http.MethodGet, "rebase/status", "", `{"inProgress":true,"progress":{"current":1,"total":2}}`)
	want(http.MethodPost, "conflicts/resolve", `{"filePath":"a.txt","content":"main and one\n"}`, `{"success":true}`)
	want(http.MethodPost, "rebase/continue", "", `{"success":false,"hasMoreConflicts":true}`)
	want(http.MethodGet, "rebase/status", "", `{"inProgress":true,"progress":{"current":2,"total":2}}`)
	want(http.MethodPost, "conflicts/resolve", `{"filePath":"a.txt","content":"main and two\n"}`, `{"success":true}`)
	want(http.MethodPost, "rebase/continue", "", `{"success":true,"hasMoreConflicts":false}`)
	want(http.MethodGet, "rebase/status", "", idle)
}
