package providers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/store"
)

// No Node child or bridge: this is the database and HTTP path available at lazy boot.
func catalogRig(t *testing.T, handler http.HandlerFunc) *rig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), store.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var cols []string
	for _, c := range columns {
		cols = append(cols, c.name)
	}
	if _, err := db.Exec(`CREATE TABLE providers (` + strings.Join(cols, ", ") + `, PRIMARY KEY(id)); CREATE TABLE app_settings (id TEXT PRIMARY KEY, settings_data TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(handler)
	t.Cleanup(up.Close)
	svc := &Service{DB: func() *sql.DB { return db }, Caps: &modelcaps.Catalog{}}
	svc.Register(router.New("all"))
	return &rig{db: db, svc: svc, url: up.URL}
}

func TestCatalogSyncRunsWithoutNode(t *testing.T) {
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.URL.Path != "/models" {
			t.Errorf("unexpected request %s", req.URL.Path)
		}
		w.Write([]byte(`{"data":[{"id":"new"},{"id":"old","native_endpoints":["/v1/chat/completions"]}]}`))
	})
	r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url, "models": `["old"]`, "availableModels": `[{"id":"old","apiFormat":"openai-responses"},{"id":"saved","capabilityOverrides":{"contextWindow":400000}}]`})
	r.insert(t, map[string]any{"id": "off", "type": "openai", "enabled": 0, "baseURL": r.url + "/off"})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&GatewayLimits{Service: r.svc, First: time.Millisecond, Every: time.Hour}).Run(ctx, nil)
	}()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(3 * time.Second); !strings.Contains(r.stored(t, "gw"), `"id":"new"`); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("Go did not add new model: %s", r.stored(t, "gw"))
		}
	}
	cancel()
	<-done
	got := r.stored(t, "gw")
	var enabled string
	if err := r.db.QueryRow(`SELECT models FROM providers WHERE id = 'gw'`).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || enabled != `["old"]` || strings.Contains(got, "openai-responses") || !strings.Contains(got, `"contextWindow":400000`) {
		t.Fatalf("requests=%d enabled=%s catalog=%s", calls.Load(), enabled, got)
	}
}

func TestCatalogSyncRejectsIncompleteLists(t *testing.T) {
	const old = `[{"id":"old"},{"id":"embed","capabilities":{"embedding":true}}]`
	for _, tc := range []struct{ id, typ, key string }{
		{"magpie", "custom", "single"},
		{"fallback", "deepseek", "single"},
		{"partial", "openrouter", "single"},
		{"paged", "anthropic", "single"},
		{"keys", "openai", "one,two"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			var requests atomic.Int32
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				switch {
				case req.URL.Query().Get("kind") == "embedding":
					w.Write([]byte(`{"data":[{"id":"new-vector","kind":"embedding"}]}`))
				case tc.id == "paged":
					w.Write([]byte(`{"data":[{"id":"first-page"}],"has_more":true}`))
				case tc.id == "magpie":
					w.Write([]byte(`{"data":[]}`))
				case tc.id == "fallback", req.URL.Path == "/images/models", req.Header.Get("Authorization") == "Bearer two":
					w.WriteHeader(http.StatusUnauthorized)
				default:
					w.Write([]byte(`{"data":[{"id":"new"}]}`))
				}
			})
			r.insert(t, map[string]any{"id": tc.id, "type": tc.typ, "apiKey": tc.key, "baseURL": r.url, "availableModels": old})
			(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
			if got := r.stored(t, tc.id); requests.Load() == 0 || got != old {
				t.Fatalf("requests=%d catalog=%s", requests.Load(), got)
			}
		})
	}
}

func TestCatalogSyncLinkedACP(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(`{"data":[{"id":"agent"},{"id":"new"}]}`))
	})
	r.insert(t, map[string]any{"id": "api", "type": "custom", "baseURL": r.url})
	r.insert(t, map[string]any{"id": "client", "type": "acp", "acpCommand": "codex-acp", "acpApiProviderId": "api",
		"availableModels": `[{"id":"agent","capabilities":{"acpEffortLevels":["high"],"acpFastMode":true,"acpUltrafast":false}}]`})
	(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, "client", false)
	got := r.stored(t, "client")
	for _, want := range []string{`"id":"new"`, `"acpEffortLevels":["high"]`, `"acpFastMode":true`, `"acpUltrafast":false`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}

func TestCatalogSyncRejectsConcurrentWrites(t *testing.T) {
	const edited = `[{"id":"saved","providerOptions":{"x":1}}]`
	var other *sql.DB
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		// A model PUT on a second SQLite connection leaves updated_at alone.
		if _, err := other.Exec(`UPDATE providers SET available_models = ? WHERE id = 'gw'`, edited); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"data":[{"id":"stale"}]}`))
	})
	var seq int
	var name, path string
	if err := r.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	var err error
	other, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url})
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	if got := r.stored(t, "gw"); got != edited {
		t.Fatalf("stale write: %s", got)
	}
}
