package workspaces

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/remotehosts"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
)

// TestG388FakeSSH is the ssh the G388 test spawns (this test binary): one
// conflicted file with ours and theirs but no base, and a continue that
// stops on the next conflict. It does nothing unless G388_FAKE_SSH is set.
func TestG388FakeSSH(t *testing.T) {
	logPath := os.Getenv("G388_FAKE_SSH")
	if logPath == "" {
		t.Skip("the G388 test's fake ssh")
	}
	script := os.Args[len(os.Args)-1]
	f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintln(f, script)
	f.Close()
	switch {
	case strings.Contains(script, "--git-path"):
		fmt.Print(".git/rebase-merge\n.git/rebase-apply\n")
	case strings.Contains(script, "--diff-filter=U"):
		fmt.Print("a.txt\n")
	case strings.Contains(script, ":2:a.txt"):
		fmt.Print("ours\n")
	case strings.Contains(script, ":3:a.txt"):
		fmt.Print("theirs\n")
	case strings.Contains(script, ":1:a.txt"):
		fmt.Fprint(os.Stderr, "fatal: path a.txt is in the index, but not at stage 1\n")
		os.Exit(128)
	case strings.Contains(script, "--continue"):
		fmt.Fprint(os.Stderr, "CONFLICT (content): Merge conflict in a.txt\n")
		os.Exit(1)
	}
	os.Exit(0)
}

// G388: a remote workspace's rebase, its state and its conflicts in Go:
// git over ssh, .git and the conflicted files through the host daemon.
func TestG388RemoteRebase(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("ALMA_NODE_REMOTE_GIT", "")
	db := prCheckoutDB(t)
	if _, err := db.Exec(`CREATE TABLE remote_hosts (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO workspaces (id, path, name, remote_host_id, show_in_list, is_worktree, created_at, updated_at) VALUES ('r', '/srv/proj', 'p', 'h1', 1, 0, 'c', 'u')`); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: func() *sql.DB { return db }}
	s.RemoteGit = func(hostID, cwd string) (func([]string) (string, []string), error) {
		return func(args []string) (string, []string) {
			script := "cd " + cwd + " && git " + strings.Join(args, " ")
			return os.Args[0], []string{"-test.run=^TestG388FakeSSH$", "u@h.example.invalid", script}
		}, nil
	}
	files := map[string]string{
		"/srv/proj/.git/rebase-merge":        "",
		"/srv/proj/.git/rebase-merge/msgnum": "2\n",
		"/srv/proj/.git/rebase-merge/end":    "3\n",
		"/srv/proj/a.txt":                    "<<<<<<< ours\n",
	}
	var writes []string
	s.RemoteCall = func(_ context.Context, host, method string, params map[string]any, _ time.Duration) (json.RawMessage, error) {
		p, _ := params["path"].(string)
		if method == "writeFile" {
			b, _ := base64.StdEncoding.DecodeString(params["b64"].(string))
			writes = append(writes, host+" "+p+" "+string(b))
			return json.RawMessage(`{}`), nil
		}
		c, ok := files[p]
		if !ok {
			return nil, &remotehosts.DaemonError{Code: "ENOENT", Message: "ENOENT: no such file or directory"}
		}
		if method == "readFile" {
			return json.RawMessage(`{"b64":"` + base64.StdEncoding.EncodeToString([]byte(c)) + `"}`), nil
		}
		return json.RawMessage(`{"type":"file"}`), nil
	}
	t.Setenv("G388_FAKE_SSH", logPath)
	r := router.New("")
	s.Register(r)
	const ws = "/api/workspaces/r/git/"
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodGet, ws+"rebase/status", "", 200)); got != `{"inProgress":true,"progress":{"current":2,"total":3}}` {
		t.Errorf("status %s", got)
	}
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodGet, ws+"conflicts", "", 200)); got != `{"conflicts":[{"path":"a.txt","oursContent":"ours\n","theirsContent":"theirs\n","conflictMarkers":"<<<<<<< ours\n"}]}` {
		t.Errorf("conflicts %s", got)
	}
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodPost, ws+"conflicts/resolve", `{"filePath":"a.txt","content":"merged\n"}`, 200)); got != `{"success":true}` {
		t.Errorf("resolve %s", got)
	}
	if strings.Join(writes, "|") != "h1 /srv/proj/a.txt merged\n" {
		t.Errorf("writes %q", writes)
	}
	routetest.Obj(t, r, http.MethodPost, ws+"conflicts/resolve", `{"filePath":"../etc/x","content":"x"}`, 403)
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodPost, ws+"rebase/continue", "", 200)); got != `{"success":false,"hasMoreConflicts":true}` {
		t.Errorf("continue %s", got)
	}
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodPost, ws+"rebase/abort", "", 200)); got != `{"success":true}` {
		t.Errorf("abort %s", got)
	}
	b, _ := os.ReadFile(logPath)
	for _, want := range []string{"git add -- a.txt\n", "git -c core.editor=: rebase --continue\n", "git rebase --abort\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("ssh log %q lacks %q", b, want)
		}
	}
	// No rebase on the host: not in progress.
	delete(files, "/srv/proj/.git/rebase-merge")
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodGet, ws+"rebase/status", "", 200)); got != `{"inProgress":false,"progress":null}` {
		t.Errorf("status after %s", got)
	}
	// Without the daemon the file-reading routes stay Node's.
	s.RemoteCall = nil
	if _, err := routetest.Do(t, r, http.MethodGet, ws+"conflicts", ""); httpx.DeferWhy(err) != "remote workspace file" {
		t.Errorf("no daemon: %v", err)
	}
}
