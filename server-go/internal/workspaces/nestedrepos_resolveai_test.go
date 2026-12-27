package workspaces

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/internal/mockllm"
	"github.com/yetone/alma/server-go/internal/providers"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
	"github.com/yetone/alma/server-go/internal/toolgen"
)

// An AI resolution goes to the repository ?repo= names. The workspace
// folder is a repository too, with a file of the same name, which must stay
// as it was.
func TestNestedRepoResolvesItsOwnConflictsWithAI(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("ALMA_USER_DATA_DIR", t.TempDir())
	t.Setenv("ALMA_PLUGINS_DIR", t.TempDir())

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
	r := router.New("")
	s.Register(r)

	git := func(dir string, args ...string) string {
		t.Helper()
		args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	write := func(dir, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir, text string) {
		t.Helper()
		write(dir, text)
		git(dir, "add", "a.txt")
		git(dir, "commit", "-q", "-m", "x")
	}

	for _, c := range []struct{ route, body string }{
		{"resolve-ai", `{"filePath":"a.txt"}`},
		{"resolve-all-ai", `{}`},
	} {
		t.Run(c.route, func(t *testing.T) {
			outer := t.TempDir()
			sub := filepath.Join(outer, "sub")
			git(outer, "init", "-q", "-b", "main")
			commit(outer, "outer\n")
			git(outer, "init", "-q", "-b", "main", sub)
			commit(sub, "base\n")
			git(sub, "switch", "-q", "-c", "theirs")
			commit(sub, "theirs\n")
			git(sub, "switch", "-q", "main")
			commit(sub, "ours\n")
			if err := exec.Command("git", "-C", sub, "merge", "theirs").Run(); err == nil {
				t.Fatal("the merge has no conflict")
			}
			if _, err := db.Exec(`INSERT INTO workspaces (id, path, name, show_in_list, is_worktree, created_at, updated_at) VALUES (?, ?, 'p', 1, 0, 'c', 'u')`, c.route, outer); err != nil {
				t.Fatal(err)
			}

			llm.Enqueue(mockllm.Reply{Text: "merged\n"})
			routetest.Obj(t, r, http.MethodPost, "/api/workspaces/"+c.route+"/git/conflicts/"+c.route+"?repo=sub", c.body, 200)

			if b, _ := os.ReadFile(filepath.Join(outer, "a.txt")); string(b) != "outer\n" {
				t.Errorf("the workspace folder's a.txt is %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(sub, "a.txt")); string(b) != "merged" {
				t.Errorf("the repository's a.txt is %q", b)
			}
			if staged := git(sub, "show", ":a.txt"); staged != "merged" {
				t.Errorf("staged %q", staged)
			}
		})
	}
}
