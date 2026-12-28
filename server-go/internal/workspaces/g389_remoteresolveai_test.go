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

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mockllm"
	"github.com/yetone/alma/server-go/internal/providers"
	"github.com/yetone/alma/server-go/internal/remotehosts"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
	"github.com/yetone/alma/server-go/internal/toolgen"
)

// TestG389FakeSSH is the ssh the G389 test spawns (this test binary): one
// conflicted file with ours and theirs. It does nothing unless
// G389_FAKE_SSH is set.
func TestG389FakeSSH(t *testing.T) {
	logPath := os.Getenv("G389_FAKE_SSH")
	if logPath == "" {
		t.Skip("the G389 test's fake ssh")
	}
	script := os.Args[len(os.Args)-1]
	f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintln(f, script)
	f.Close()
	switch {
	case strings.Contains(script, "--diff-filter=U"):
		fmt.Print("a.txt\n")
	case strings.Contains(script, ":2:a.txt"):
		fmt.Print("ours\n")
	case strings.Contains(script, ":3:a.txt"):
		fmt.Print("theirs\n")
	case strings.Contains(script, ":1:a.txt"):
		os.Exit(128)
	}
	os.Exit(0)
}

func resolveAIService(t *testing.T) (*Service, *mockllm.Server) {
	t.Helper()
	t.Setenv("ALMA_USER_DATA_DIR", t.TempDir())
	t.Setenv("ALMA_PLUGINS_DIR", t.TempDir())
	t.Setenv("ALMA_NODE_REMOTE_GIT", "")
	llm := mockllm.New()
	t.Cleanup(llm.Close)
	db := prCheckoutDB(t)
	for _, q := range []string{
		`CREATE TABLE remote_hosts (id TEXT PRIMARY KEY)`,
		`CREATE TABLE providers (id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, models TEXT NOT NULL DEFAULT '[]',
 available_models TEXT NOT NULL DEFAULT '[]', api_key TEXT NOT NULL, base_url TEXT, api_version TEXT, is_response_api INTEGER,
 use_max_completion_tokens INTEGER, custom_headers TEXT, enabled INTEGER NOT NULL DEFAULT 1, acp_args TEXT,
 acp_mcp_server_ids TEXT, acp_model_mapping TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE app_settings (id TEXT PRIMARY KEY, settings_data TEXT NOT NULL, created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE aux_usage_records (id TEXT PRIMARY KEY, purpose TEXT NOT NULL, model TEXT, provider_id TEXT, thread_id TEXT,
 date TEXT NOT NULL, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
 cached_input_tokens INTEGER NOT NULL DEFAULT 0, cache_write_input_tokens INTEGER NOT NULL DEFAULT 0,
 reasoning_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0, timestamp TEXT NOT NULL,
 created_at TEXT NOT NULL)`,
		`INSERT INTO app_settings (id, settings_data) VALUES ('default', '{"toolModel":{"model":"p1:m1"}}')`,
		`INSERT INTO workspaces (id, path, name, remote_host_id, show_in_list, is_worktree, created_at, updated_at) VALUES ('r', '/srv/proj', 'p', 'h1', 1, 0, 'c', 'u')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO providers (id, name, type, api_key, base_url, created_at, updated_at) VALUES ('p1', 'P', 'custom', 'k', ?, 'c', 'u')`, llm.URL+"/v1"); err != nil {
		t.Fatal(err)
	}
	dbf := func() *sql.DB { return db }
	s := &Service{DB: dbf, Gen: &toolgen.Service{DB: dbf, Net: &providers.Streamer{DB: dbf},
		Internal: ai.Internal{RetrySleep: func(context.Context, time.Duration) error { return nil }}}}
	return s, llm
}

func TestG389RemoteResolveAI(t *testing.T) {
	s, llm := resolveAIService(t)
	logPath := filepath.Join(t.TempDir(), "ssh.log")
	s.RemoteGit = func(hostID, cwd string) (func([]string) (string, []string), error) {
		return func(args []string) (string, []string) {
			script := "cd " + cwd + " && git " + strings.Join(args, " ")
			return os.Args[0], []string{"-test.run=^TestG389FakeSSH$", "u@h.example.invalid", script}
		}, nil
	}
	var writes []string
	s.RemoteCall = func(_ context.Context, host, method string, params map[string]any, _ time.Duration) (json.RawMessage, error) {
		p, _ := params["path"].(string)
		switch {
		case method == "writeFile":
			b, _ := base64.StdEncoding.DecodeString(params["b64"].(string))
			writes = append(writes, host+" "+p+" "+string(b))
			return json.RawMessage(`{}`), nil
		case method == "readFile" && p == "/srv/proj/a.txt":
			return json.RawMessage(`{"b64":"` + base64.StdEncoding.EncodeToString([]byte("<<<<<<< ours\n")) + `"}`), nil
		}
		return nil, &remotehosts.DaemonError{Code: "ENOENT", Message: "ENOENT: no such file or directory"}
	}
	t.Setenv("G389_FAKE_SSH", logPath)
	r := router.New("")
	s.Register(r)
	const ws = "/api/workspaces/r/git/conflicts/"
	routetest.Obj(t, r, http.MethodPost, ws+"resolve-ai", `{"filePath":"zz.txt"}`, 404)
	llm.Enqueue(mockllm.Reply{Text: "merged\n"})
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodPost, ws+"resolve-ai", `{"filePath":"a.txt"}`, 200)); got != `{"filePath":"a.txt","resolvedContent":"merged","explanation":"AI resolved the conflict","confidence":"medium"}` {
		t.Errorf("resolve-ai %s", got)
	}
	llm.Enqueue(mockllm.Reply{Text: "merged two\n"})
	if got := jsonx.MarshalString(routetest.Obj(t, r, http.MethodPost, ws+"resolve-all-ai", `{}`, 200)); got != `{"results":[{"filePath":"a.txt","resolvedContent":"merged two","explanation":"AI resolved the conflict","confidence":"medium"}]}` {
		t.Errorf("resolve-all-ai %s", got)
	}
	if strings.Join(writes, "|") != "h1 /srv/proj/a.txt merged|h1 /srv/proj/a.txt merged two" {
		t.Errorf("writes %q", writes)
	}
	reqs := llm.RequestsOf(mockllm.KindChat)
	if len(reqs) != 2 || !strings.Contains(string(reqs[0].Body), "theirs") {
		t.Errorf("model requests %d", len(reqs))
	}
	if b, _ := os.ReadFile(logPath); strings.Count(string(b), "cd /srv/proj && git add -- a.txt\n") != 2 {
		t.Errorf("ssh log %q", b)
	}
}
