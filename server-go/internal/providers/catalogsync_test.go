package providers

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/nodebridge"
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
	reg := router.New("all")
	svc.Register(reg)
	return &rig{db: db, svc: svc, reg: reg, url: up.URL}
}

// Arbitrary tenant headers are credentials too. A second port is a second origin.
func TestCatalogRedirects(t *testing.T) {
	var crossed, local atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		crossed.Add(1)
		w.Write([]byte(`{"data":[{"id":"foreign"}]}`))
	}))
	defer other.Close()
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/safe/v1/models":
			http.Redirect(w, req, "/same", http.StatusTemporaryRedirect)
		case "/same":
			if req.Header.Get("x-api-key") == "fixture" && req.Header.Get("X-Tenant") == "private" {
				local.Add(1)
			}
			w.Write([]byte(`{"data":[{"id":"local"}]}`))
		default:
			http.Redirect(w, req, other.URL, http.StatusFound)
		}
	})
	for _, id := range []string{"safe", "unsafe"} {
		r.insert(t, map[string]any{"id": id, "type": "custom", "apiFormat": "anthropic", "apiKey": "fixture", "baseURL": r.url + "/" + id + "/v1", "customHeaders": `{"X-Tenant":"private","x-goog-api-key":"fixture"}`})
	}
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	if crossed.Load() != 0 || local.Load() != 1 || !strings.Contains(r.stored(t, "safe"), `"local"`) || r.stored(t, "unsafe") != "[]" {
		t.Fatalf("local=%d foreign=%d", local.Load(), crossed.Load())
	}
}

// Prove the TLS endpoint was reached, not merely that a failed handshake preserved storage.
func TestCatalogRejectsDowngrade(t *testing.T) {
	var secure, plain atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		plain.Add(1)
		w.Write([]byte(`{"data":[{"id":"wrong"}]}`))
	})
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		secure.Add(1)
		http.Redirect(w, req, r.url, http.StatusTemporaryRedirect)
	}))
	defer tls.Close()
	client := tls.Client()
	client.CheckRedirect = checkCatalogRedirect
	res, err := client.Get(tls.URL + "/models")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if secure.Load() != 1 || plain.Load() != 0 || res.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("HTTPS=%d HTTP=%d", secure.Load(), plain.Load())
	}
}

// A short list can omit settings or previously advertised limits, not revoke them.
func TestCatalogGatewayPersistence(t *testing.T) {
	for _, mode := range []string{"manual", "scheduled"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				if req.RequestURI != "/tenant/v1/models" || req.Header.Get("X-Tenant") != "tenant" {
					t.Errorf("wrong gateway request: %s", req.RequestURI)
				}
				if calls.Add(1) == 1 {
					w.Write([]byte(`{"data":[{"id":"gpt-4o","context_window":321000,"max_output_tokens":6000,"service_tiers":["priority"],"reasoning_levels":["high"]}]}`))
				} else {
					w.Write([]byte(`{"data":[{"id":"gpt-4o","max_output_tokens":7000}]}`))
				}
			})
			r.insert(t, map[string]any{"id": "gw", "type": "openai", "baseURL": r.url + "/tenant/v1///", "customHeaders": `{"X-Tenant":"tenant"}`, "availableModels": `[{"id":"gpt-4o","name":"My name","isManual":true,"apiFormat":"anthropic"},{"id":"saved","extraBody":{"a":1}},{"id":"gone"}]`})
			for range 2 {
				if mode == "manual" {
					// Route admission requires a bridge; modelcaps runs locally without a child.
					r.svc.Bridge = nodebridge.New(nil, "")
					if code, _ := r.fetchModels(t, "gw"); code != 200 {
						t.Fatal(code)
					}
				} else {
					(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
				}
			}
			got := r.stored(t, "gw")
			for _, want := range []string{`"name":"My name"`, `"isManual":true`, `"apiFormat":"anthropic"`, `"id":"saved"`, `"contextWindow":321000`, `"maxOutputTokens":7000`, `"serviceTiers":["priority"]`, `"reasoningLevels":["high"]`} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %s in %s", want, got)
				}
			}
			if strings.Contains(got, `"gone"`) {
				t.Fatal(got)
			}
		})
	}
}

func TestCatalogZaiDefaultDestination(t *testing.T) {
	row := jsonx.NewObject()
	row.Set("type", "zai-coding-plan")
	row.Set("apiKey", "fixture")
	urls, _, err := linkedCatalogRequest("claude-code-acp", row)
	if err != nil || len(urls) != 1 || urls[0] != "https://api.z.ai/api/coding/paas/v4/models" {
		t.Fatal(urls, err)
	}
}

// Unsupported links must stop before either the network or the agent sees the key.
func TestManualLinkedDestination(t *testing.T) {
	for _, tc := range []struct{ typ, base, path string }{
		{"zai-coding-plan", "/zai/", "/zai/models"},
		{"custom", "", ""},
		{"custom", "/tenant/v1/", "/tenant/v1/models"},
		{"anthropic", "/tenant", "/tenant/v1/models"},
		{"anthropic", "/tenant/v1/", "/tenant/v1/models"},
	} {
		t.Run(tc.typ+tc.base, func(t *testing.T) {
			var calls atomic.Int32
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if req.URL.Path != tc.path || (tc.typ == "anthropic" && req.Header.Get("x-api-key") != "fixture") ||
					(tc.typ == "zai-coding-plan" && req.Header.Get("Authorization") != "Bearer fixture") {
					t.Errorf("unexpected linked request to %s", req.URL.Path)
				}
				w.Write([]byte(`{"data":[{"id":"listed"}]}`))
			})
			base := tc.base
			if base != "" {
				base = r.url + base
			}
			r.insert(t, map[string]any{"id": "api", "type": tc.typ, "baseURL": base, "apiKey": "fixture"})
			r.insert(t, map[string]any{"id": "agent", "type": "acp", "acpCommand": "claude-code-acp", "acpApiProviderId": "api"})
			r.svc.Bridge = nodebridge.New(nil, "")
			code, _ := r.fetchModels(t, "agent")
			if tc.path == "" {
				if calls.Load() != 0 || code != 502 || r.stored(t, "agent") != "[]" {
					t.Fatalf("unverified link: calls=%d code=%d", calls.Load(), code)
				}
			} else if calls.Load() != 1 || code != 200 || !strings.Contains(r.stored(t, "agent"), `"listed"`) {
				t.Fatalf("valid link: calls=%d code=%d", calls.Load(), code)
			}
		})
	}
}

// A configuration write during HTTP invalidates the agent's result, even when its own row stayed unchanged.
func TestManualLinkedConflict(t *testing.T) {
	var other *sql.DB
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if _, err := other.Exec(`UPDATE providers SET enabled=0 WHERE id='api'`); err != nil {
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
	r.insert(t, map[string]any{"id": "api", "type": "custom", "baseURL": r.url})
	r.insert(t, map[string]any{"id": "agent", "type": "acp", "acpCommand": "codex-acp", "acpApiProviderId": "api"})
	r.svc.Bridge = nodebridge.New(nil, "")
	if code, _ := r.fetchModels(t, "agent"); code != 409 || r.stored(t, "agent") != "[]" {
		t.Fatalf("code=%d stored=%s", code, r.stored(t, "agent"))
	}
}

// One wire response may feed different model schemas, never another key.
func TestCatalogSourceIdentity(t *testing.T) {
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"data":[{"id":"` + req.Header.Get("Authorization") + `"}]}`))
	})
	for _, id := range []string{"api", "other"} {
		r.insert(t, map[string]any{"id": id, "type": "openai", "apiKey": id, "baseURL": r.url})
	}
	r.insert(t, map[string]any{"id": "client", "type": "acp", "acpCommand": "codex-acp", "acpApiProviderId": "api"})
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	if calls.Load() != 2 || !strings.Contains(r.stored(t, "api"), "Bearer api") || !strings.Contains(r.stored(t, "client"), "Bearer api") || !strings.Contains(r.stored(t, "other"), "Bearer other") {
		t.Fatalf("requests=%d client=%s", calls.Load(), r.stored(t, "client"))
	}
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

func TestCatalogSyncRejectsPartialPages(t *testing.T) {
	const old = `[{"id":"old"}]`
	for _, typ := range []string{"moonshot", "volcengine", "opencode-go", "acp"} {
		for _, tc := range []struct {
			name, fields string
			status       int
		}{
			{"has_more", `"has_more":true`, http.StatusOK},
			{"nextPageToken", `"nextPageToken":"more"`, http.StatusOK},
			{"partial", `"has_more":false`, http.StatusPartialContent},
			{"complete", `"has_more":false,"nextPageToken":""`, http.StatusOK},
		} {
			t.Run(typ+"/"+tc.name, func(t *testing.T) {
				var calls atomic.Int32
				r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
					calls.Add(1)
					w.WriteHeader(tc.status)
					w.Write([]byte(`{"data":[{"id":"new"}],` + tc.fields + `}`))
				})
				row := map[string]any{"id": "target", "type": typ, "baseURL": r.url, "availableModels": old}
				if typ == "acp" {
					r.insert(t, map[string]any{"id": "api", "type": "custom", "baseURL": r.url})
					row["acpCommand"], row["acpApiProviderId"] = "claude-code-acp", "api"
				}
				r.insert(t, row)
				(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, snapshotCatalog(t.Context(), r.db, "target"), nil)
				got := r.stored(t, "target")
				if calls.Load() != 1 {
					t.Fatalf("requests=%d", calls.Load())
				}
				if tc.name == "complete" {
					if !strings.Contains(got, `"id":"new"`) {
						t.Fatalf("complete catalog not stored: %s", got)
					}
				} else if got != old {
					t.Fatalf("partial catalog replaced stored models: %s", got)
				}
			})
		}
	}
}

func TestCatalogSyncLinkedOpenRouterDestination(t *testing.T) {
	for _, cmd := range []string{"claude-code-acp", "codex-acp"} {
		t.Run(cmd, func(t *testing.T) {
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.RequestURI != "/tenant/v1/models" || req.Header.Get("Authorization") != "Bearer fixture" {
					t.Errorf("unexpected linked request: %s %s or wrong authorization", req.Method, req.RequestURI)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Write([]byte(`{"data":[{"id":"tenant-model"}]}`))
			})
			// Trap non-loopback requests at the fixture even if the official URL regresses.
			port := strings.TrimPrefix(r.url, "http://127.0.0.1:")
			settings := `{"network":{"retryAttempts":0,"proxy":{"enabled":true,"host":"127.0.0.1","port":` + port + `}}}`
			if _, err := r.db.Exec(`INSERT INTO app_settings VALUES ('default', ?)`, settings); err != nil {
				t.Fatal(err)
			}
			r.insert(t, map[string]any{"id": "api", "type": "openrouter", "baseURL": r.url + "/tenant/v1/", "apiKey": "fixture"})
			r.insert(t, map[string]any{"id": "client", "type": "acp", "acpCommand": cmd, "acpApiProviderId": "api"})
			(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, snapshotCatalog(t.Context(), r.db, "client"), nil)
			if got := r.stored(t, "client"); !strings.Contains(got, `"id":"tenant-model"`) {
				t.Fatalf("missing linked model: %s", got)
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
	(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, snapshotCatalog(t.Context(), r.db, "client"), nil)
	got := r.stored(t, "client")
	for _, want := range []string{`"id":"new"`, `"acpEffortLevels":["high"]`, `"acpFastMode":true`, `"acpUltrafast":false`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}

func TestCatalogSharedResponseBeforeManualFetch(t *testing.T) {
	t.Run("changed", func(t *testing.T) { sharedBeforeManual(t, false) })
	t.Run("unchanged", func(t *testing.T) { sharedBeforeManual(t, true) })
}

func sharedBeforeManual(t *testing.T, replay bool) {
	var requests atomic.Int32
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/gate/models" {
			close(entered)
			<-release
		} else if requests.Add(1) > 1 {
			w.Write([]byte(`{"data":[{"id":"manual"}]}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"earlier"}]}`))
	})
	r.svc.Bridge = nodebridge.New(nil, "")
	for _, id := range []string{"a", "gate", "b"} {
		base := r.url
		if id == "gate" {
			base += "/gate"
		}
		r.insert(t, map[string]any{"id": id, "type": "openai", "baseURL": base})
	}
	if replay {
		requests.Store(1)
		if code, _ := r.fetchModels(t, "b"); code != 200 || !strings.Contains(r.stored(t, "b"), `"manual"`) {
			t.Fatal("could not prime manual catalog")
		}
		requests.Store(0)
		if _, err := r.db.Exec(`CREATE TRIGGER no_replay BEFORE UPDATE OF available_models ON providers
			WHEN NEW.id='b' AND NEW.available_models=OLD.available_models BEGIN SELECT RAISE(ABORT, 'redundant write'); END`); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		defer close(done)
		(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	}()
	func() {
		defer close(release)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("pass did not reach the gate")
		}
		if !strings.Contains(r.stored(t, "a"), `"earlier"`) {
			t.Fatal("first catalog not yet committed")
		}
		if code, _ := r.fetchModels(t, "b"); code != 200 || !strings.Contains(r.stored(t, "b"), `"manual"`) {
			t.Fatal("manual fetch did not commit")
		}
	}()
	<-done
	if got := r.stored(t, "b"); !strings.Contains(got, `"manual"`) || requests.Load() != 2 {
		t.Fatalf("later consumer reverted: %s (requests=%d)", got, requests.Load())
	}
}

func TestCatalogRechecksQueueBeforeHTTP(t *testing.T) {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var stale atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/gate/models" {
			close(entered)
			<-release
		} else {
			stale.Add(1)
			t.Errorf("unexpected request after PUT: %s", req.URL.Path)
		}
		w.Write([]byte(`{"data":[{"id":"fresh"}]}`))
	})
	for _, id := range []string{"gate", "disabled", "changed", "source"} {
		r.insert(t, map[string]any{"id": id, "type": "openai", "baseURL": r.url + "/" + id})
	}
	r.insert(t, map[string]any{"id": "agent", "type": "acp", "acpCommand": "codex-acp", "acpApiProviderId": "source"})
	go func() {
		defer close(done)
		(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	}()
	func() {
		defer close(release)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("pass did not reach the gate")
		}
		for id, body := range map[string]string{"disabled": `{"enabled":false}`, "changed": `{"apiKey":"replacement"}`, "source": `{"enabled":false}`} {
			if w, err := r.do(t, "PUT", "/api/providers/"+id, body); err != nil || w.Code != 200 {
				t.Fatalf("PUT %s: %v %d", id, err, w.Code)
			}
		}
	}()
	<-done
	if stale.Load() != 0 || !strings.Contains(r.stored(t, "gate"), `"fresh"`) || r.stored(t, "agent") != "[]" {
		t.Fatalf("stale requests: %d, gate: %s, agent: %s", stale.Load(), r.stored(t, "gate"), r.stored(t, "agent"))
	}
}

func TestCatalogPages(t *testing.T) {
	for _, typ := range []string{"google", "anthropic", "linked", "custom"} {
		t.Run(typ, func(t *testing.T) {
			var calls atomic.Int32
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				key, cursor := req.Header.Get("x-api-key"), req.URL.Query().Get("after_id")
				if typ == "google" {
					key, cursor = req.Header.Get("x-goog-api-key"), req.URL.Query().Get("pageToken")
					if req.URL.Query().Get("key") != key {
						t.Error("Google key mismatch")
					}
				} else if req.Header.Get("anthropic-version") != "2023-06-01" {
					t.Error("missing version")
				}
				if req.URL.Path != "/tenant/v1/models" || (key != "a" && key != "b") || (cursor != "" && cursor != key+"+&/") {
					t.Errorf("unexpected page request %s", req.URL)
				}
				if typ == "google" {
					if cursor == "" {
						w.Write([]byte(`{"models":[{"name":"models/` + key + `1"}],"nextPageToken":"` + key + `+&/"}`))
					} else {
						w.Write([]byte(`{"models":[{"name":"models/` + key + `2"}]}`))
					}
				} else if cursor == "" {
					w.Write([]byte(`{"data":[{"id":"` + key + `+&/"}],"has_more":true,"last_id":"` + key + `+&/"}`))
				} else {
					w.Write([]byte(`{"data":[{"id":"` + key + `2"}],"has_more":false}`))
				}
			})
			r.svc.Bridge = nodebridge.New(nil, "")
			row := map[string]any{"id": "target", "type": typ, "baseURL": r.url + "/tenant/v1", "apiKey": "a,b"}
			if typ == "linked" {
				r.insert(t, map[string]any{"id": "src", "type": "anthropic", "apiKey": "a,b", "baseURL": r.url + "/tenant/v1"})
				row = map[string]any{"id": "target", "type": "acp", "acpCommand": "claude-code-acp", "acpApiProviderId": "src"}
			} else if typ == "custom" {
				row["apiFormat"] = "anthropic"
			}
			r.insert(t, row)
			(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
			if got := r.stored(t, "target"); !strings.Contains(got, `"a2"`) || !strings.Contains(got, `"b2"`) || calls.Load() != 4 {
				t.Errorf("background: %s (%d calls)", got, calls.Load())
			}
			code, out := r.fetchModels(t, "target")
			ids, _ := out.Val("data").([]any)
			if code != 200 || len(ids) != 4 || ids[1] != "a2" || ids[3] != "b2" || calls.Load() != 8 {
				t.Fatalf("manual: %d %v (%d calls)", code, ids, calls.Load())
			}
		})
	}
}

func TestCatalogBadContinuation(t *testing.T) {
	for _, body := range []string{`{"data":[{"id":"next"}],"has_more":true,"last_id":"next"}`, `{"data":[null]}`, `{"data":[]}`, `{"data":[{"id":"bad"}],"nextPageToken":"other"}`} {
		var calls atomic.Int32
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			if calls.Add(1) == 1 {
				w.Write([]byte(`{"data":[{"id":"next"}],"has_more":true,"last_id":"next"}`))
			} else {
				w.Write([]byte(body))
			}
		})
		r.insert(t, map[string]any{"id": "api", "type": "anthropic", "baseURL": r.url, "availableModels": `[{"id":"old"}]`})
		(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
		if got := r.stored(t, "api"); got != `[{"id":"old"}]` || calls.Load() != 2 {
			t.Errorf("continuation %s: %s (%d calls)", body, got, calls.Load())
		}
	}
}

func TestCatalogPageLimitAndCancellation(t *testing.T) {
	for _, limit := range []int32{2, 100} {
		ctx, cancel := context.WithCancel(t.Context())
		var calls atomic.Int32
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			page := calls.Add(1)
			if limit == 2 && page == 2 {
				cancel()
			}
			if page > limit {
				w.Write([]byte(`{"models":[{"name":"models/end"}]}`))
				return
			}
			w.Write([]byte(`{"models":[{"name":"models/new"}],"nextPageToken":"` + strings.Repeat("x", int(page)) + `"}`))
		})
		r.insert(t, map[string]any{"id": "api", "type": "google", "baseURL": r.url, "availableModels": `[{"id":"old"}]`})
		(&GatewayLimits{Service: r.svc}).syncCatalogs(ctx, false)
		cancel()
		if got := r.stored(t, "api"); got != `[{"id":"old"}]` || calls.Load() != limit {
			t.Errorf("limit %d: %s (%d calls)", limit, got, calls.Load())
		}
	}
}

func TestCatalogManualFormatAfterPut(t *testing.T) {
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		endpoint := "/responses"
		if calls.Add(1) > 1 {
			endpoint = "/chat/completions"
		}
		w.Write([]byte(`{"data":[{"id":"auto","native_endpoints":["` + endpoint + `"]},{"id":"legacy"}]}`))
	})
	r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url, "availableModels": `[{"id":"auto","isManual":true},{"id":"legacy","isManual":true,"apiFormat":"openai-responses"}]`})
	r.svc.Bridge = nodebridge.New(nil, "")
	if code, _ := r.fetchModels(t, "gw"); code != 200 || strings.Count(r.stored(t, "gw"), `"openai-responses"`) != 2 {
		t.Fatal(r.stored(t, "gw"))
	}
	r.svc.Bridge = nil
	w, err := r.do(t, "PUT", "/api/providers/gw/models", `{"models":[],"availableModels":[{"id":"auto","isManual":true,"apiFormat":"openai-responses"},{"id":"legacy","isManual":true,"apiFormatDetected":true}]}`)
	if err != nil || w.Code != 200 {
		t.Fatal(err, w.Code)
	}
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	got := r.stored(t, "gw")
	before, after, _ := strings.Cut(got, `"id":"legacy"`)
	if strings.Contains(before, "apiFormat") || !strings.Contains(after, `"apiFormat":"openai-responses"`) || calls.Load() != 2 {
		t.Fatal(got)
	}
}

func TestCatalogFailedSecondKeyPage(t *testing.T) {
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("x-api-key") == "a" {
			w.Write([]byte(`{"data":[{"id":"first"}]}`))
		} else if req.URL.Query().Get("after_id") == "next" {
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.Write([]byte(`{"data":[{"id":"next"}],"has_more":true,"last_id":"next"}`))
		}
	})
	r.insert(t, map[string]any{"id": "api", "type": "anthropic", "apiKey": "a,b", "baseURL": r.url, "availableModels": `[{"id":"old"}]`})
	r.svc.Bridge = nodebridge.New(nil, "")
	code, out := r.fetchModels(t, "api")
	if calls.Load() != 3 || code < 400 || r.stored(t, "api") != `[{"id":"old"}]` {
		t.Fatal(code, jsonx.MarshalString(out), r.stored(t, "api"), calls.Load())
	}
}

func TestCatalogFallbackPreview(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	r.svc.Bridge = nodebridge.New(nil, "")
	r.insert(t, map[string]any{"id": "ds", "type": "deepseek", "baseURL": r.url, "availableModels": `[{"id":"old"}]`})
	code, out := r.fetchModels(t, "ds")
	if code != 200 || out.Val("preview") != true || !strings.Contains(jsonx.MarshalString(out.Val("data")), "deepseek-") || r.stored(t, "ds") != `[{"id":"old"}]` {
		t.Fatalf("%d preview=%v data=%s stored=%s", code, out.Val("preview"), jsonx.MarshalString(out.Val("data")), r.stored(t, "ds"))
	}
}

func TestManualLinkedKeys(t *testing.T) {
	for _, typ := range []string{"custom", "openai"} {
		t.Run(typ, func(t *testing.T) {
			var calls atomic.Int32
			var partial atomic.Bool
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				switch req.Header.Get("Authorization") {
				case "Bearer one":
					w.Write([]byte(`{"data":[{"id":"shared"},{"id":"first"}]}`))
				case "Bearer two":
					if partial.Load() {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Write([]byte(`{"data":[{"id":"second"},{"id":"shared"}]}`))
				default:
					t.Error("expected a single key per request")
					w.WriteHeader(http.StatusUnauthorized)
				}
			})
			r.svc.Bridge = nodebridge.New(nil, "")
			r.insert(t, map[string]any{"id": "api", "type": typ, "baseURL": r.url + "/v1", "apiKey": "one,two"})
			r.insert(t, map[string]any{"id": "agent", "type": "acp", "acpCommand": "codex-acp", "acpApiProviderId": "api"})
			(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, snapshotCatalog(t.Context(), r.db, "agent"), nil)
			if calls.Load() != 0 {
				t.Fatal("timer requested a multi-key link")
			}
			code, out := r.fetchModels(t, "agent")
			full := r.stored(t, "agent")
			if code != 200 || out.Has("preview") || jsonx.MarshalString(out.Val("data")) != `["shared","first","second"]` || calls.Load() != 2 || !strings.Contains(full, `"second"`) {
				t.Fatalf("full: %d %s, calls=%d", code, jsonx.MarshalString(out), calls.Load())
			}
			partial.Store(true)
			code, out = r.fetchModels(t, "agent")
			if code != 200 || out.Val("preview") != true || !jsonx.Truthy(out.Val("warning")) || jsonx.MarshalString(out.Val("data")) != `["shared","first"]` || calls.Load() != 4 || r.stored(t, "agent") != full {
				t.Fatalf("partial: %d %s, calls=%d", code, jsonx.MarshalString(out), calls.Load())
			}
		})
	}
}

func TestCatalogOpenRouterPreview(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/images/models" || strings.HasPrefix(req.URL.Path, "/offline/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"data":[{"id":"chat"}]}`))
	})
	r.insert(t, map[string]any{"id": "or", "type": "openrouter", "baseURL": r.url, "availableModels": `[{"id":"old"}]`})
	r.svc.Bridge = nodebridge.New(nil, "")
	code, out := r.fetchModels(t, "or")
	if code != 200 || out.Val("preview") != true || !jsonx.Truthy(out.Val("warning")) || jsonx.MarshalString(out.Val("data")) != `["chat"]` || r.stored(t, "or") != `[{"id":"old"}]` {
		t.Fatal(jsonx.MarshalString(out), r.stored(t, "or"))
	}
	r.insert(t, map[string]any{"id": "offline", "type": "openrouter", "baseURL": r.url + "/offline", "availableModels": `[{"id":"old"}]`})
	code, out = r.fetchModels(t, "offline")
	if code != 200 || out.Val("preview") != true || out.Has("warning") || r.stored(t, "offline") != `[{"id":"old"}]` {
		t.Fatal("the fixed fallback is a preview without a partial-success warning", jsonx.MarshalString(out))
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

func TestCatalogSyncGatewayHeaders(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/models" || req.Header.Get("X-Team") != "team" || req.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"data":[{"id":"team-model"}]}`))
	})
	r.insert(t, map[string]any{"id": "gw", "type": "openai", "baseURL": r.url + "/v1/", "customHeaders": `{"X-Team":"team"}`})
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	if got := r.stored(t, "gw"); !strings.Contains(got, `"id":"team-model"`) {
		t.Fatalf("gateway did not accept the catalog request: %s", got)
	}
}

func TestCatalogSyncDuplicateSettings(t *testing.T) {
	const stored = `[{"id":"m","name":"Alias","isManual":true,"capabilityOverrides":{"contextWindow":400000,"vision":false,"pricing":{"input":0}},"extraBody":"first"},
		{"id":"m","name":"Other","capabilityOverrides":{"vision":true,"streaming":true,"pricing":{"input":9,"output":8}},"providerOptions":{"effort":"high"},"extraBody":"second"},
		{"id":"m","customHeaders":"headers"}]`
	for _, id := range []string{"m", "other"} {
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			w.Write([]byte(`{"data":[{"id":"` + id + `"}]}`))
		})
		r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url, "availableModels": stored})
		(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
		got := r.stored(t, "gw")
		if strings.Count(got, `"id":"m"`) != 1 {
			t.Errorf("duplicate settings rows: %s", got)
		}
		for _, want := range []string{`"name":"Alias"`, `"isManual":true`, `"contextWindow":400000`, `"vision":false`, `"input":0`, `"output":8`, `"streaming":true`, `"effort":"high"`, `"extraBody":"first"`, `"customHeaders":"headers"`} {
			if !strings.Contains(got, want) || strings.Contains(got, `"vision":true`) {
				t.Errorf("refresh %s: expected %s with first-row vision in %s", id, want, got)
				break
			}
		}
	}
}

func syncGatewayCatalog(t *testing.T, stored, items string) string {
	t.Helper()
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(`{"data":` + items + `}`))
	})
	r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url, "availableModels": stored})
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	return r.stored(t, "gw")
}

func TestCatalogSyncExplicitClears(t *testing.T) {
	const stored = `[{"id":"m","customHeaders":null,"extraBody":null,"imageGenerationMode":null},
		{"id":"m","customHeaders":"old","extraBody":"old","imageGenerationMode":"async"}]`
	got := syncGatewayCatalog(t, stored, `[{"id":"m"}]`)
	m := modelOf(t, got, "m")
	for _, key := range []string{"customHeaders", "extraBody", "imageGenerationMode"} {
		if m == nil || !m.Has(key) || m.Val(key) != nil {
			t.Errorf("lost explicit clear for %s: %s", key, got)
		}
	}
}

func TestCatalogSyncImageOutput(t *testing.T) {
	const stored = `[{"id":"unspecified","capabilities":{"imageOutput":true}},{"id":"chat","capabilities":{"imageOutput":true}},
		{"id":"nested","capabilities":{"imageOutput":true}},{"id":"flat","capabilities":{"imageOutput":true}},
		{"id":"draw","capabilities":{"imageOutput":false}},{"id":"text","capabilities":{"imageOutput":false}}]`
	const items = `[{"id":"unspecified","modalities":{"input":["text"]}},{"id":"chat","kind":"chat"},
		{"id":"nested","modalities":{"output":["text"]}},{"id":"flat","output_modalities":[]},{"id":"draw","kind":"image"},{"id":"text"}]`
	got := syncGatewayCatalog(t, stored, items)
	for id, want := range map[string]bool{"unspecified": true, "chat": false, "nested": false, "flat": false, "draw": true, "text": false} {
		if capsOf(t, got, id).Val("imageOutput") != want {
			t.Errorf("expected imageOutput=%t for %s: %s", want, id, got)
		}
	}
}

func TestCatalogSyncEmbeddingSupplement(t *testing.T) {
	const next = `{"id":"new","kind":"embedding"}`
	for _, row := range []string{`{"kind":"embedding"}`, `null`, `{"id":" ","kind":"embedding"}`, next} {
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Query().Get("kind") == "embedding" {
				w.Write([]byte(`{"data":[{"id":"drawer","kind":"image"},` + next + `,` + row + `]}`))
				return
			}
			w.Write([]byte(`{"data":[{"id":"chat","magpie_label":"Chat"}]}`))
		})
		r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url,
			"availableModels": `[{"id":"old","capabilities":{"embedding":true}}]`})
		(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
		got := r.stored(t, "gw")
		want := "old"
		if row == next {
			want = "new"
		}
		if len(mustParse(t, got).([]any)) != 2 || modelOf(t, got, "chat") == nil || capsOf(t, got, want).Val("embedding") != true {
			t.Errorf("supplement with %s: %s", row, got)
		}
	}
}

func gatewayUpdates(t *testing.T, ctx context.Context, conn *websocket.Conn) int {
	t.Helper()
	for n := 0; ; n++ {
		_, frame, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if string(frame) == "end" {
			return n
		}
		event := mustParse(t, string(frame))
		if propOf(event, "type") != "provider_updated" || propOf(propOf(event, "data"), "id") != "gw" {
			t.Fatalf("unexpected event: %s", frame)
		}
	}
}

func TestCatalogSyncGatewayReplay(t *testing.T) {
	steps := []struct {
		tiers  string
		writes int
	}{
		{`["priority"]`, 1},
		{`["priority"]`, 1},
		{`["priority","default"]`, 2},
		{`["default","priority"]`, 3},
		{`["default","priority"]`, 3}, // manual replay of the same catalog
	}
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) {
			t.Errorf("unexpected request %s", req.URL)
			return
		}
		w.Write([]byte(`{"data":[{"id":"unknown","reasoning_levels":["high"],"service_tiers":` + steps[i].tiers + `}]}`))
	})
	r.insert(t, map[string]any{"id": "gw", "type": "custom", "baseURL": r.url})
	if _, err := r.db.Exec(`CREATE TABLE writes (id TEXT);
		CREATE TRIGGER log_catalog AFTER UPDATE OF available_models ON providers
		BEGIN INSERT INTO writes VALUES (NEW.id); END`); err != nil {
		t.Fatal(err)
	}
	ws := httptest.NewServer(r.svc.Channel)
	defer ws.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ws.URL, "http")+"/ws/providers", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	g := &GatewayLimits{Service: r.svc}
	updates := 0
	for i, step := range steps {
		if i == len(steps)-1 {
			r.svc.Bridge = nodebridge.New(nil, "")
			if code, _ := r.fetchModels(t, "gw"); code != 200 {
				t.Fatalf("manual replay: %d", code)
			}
		} else {
			g.syncCatalogs(ctx, false)
		}
		// A marker on the same queue lets us check silence without a sleep.
		r.svc.Channel.Broadcast([]byte("end"), nil)
		updates += gatewayUpdates(t, ctx, conn)
		var writes int
		if err := r.db.QueryRow(`SELECT count(*) FROM writes`).Scan(&writes); err != nil {
			t.Fatal(err)
		}
		got := r.stored(t, "gw")
		caps := capsOf(t, got, "unknown")
		if jsonx.MarshalString(caps.Val("serviceTiers")) != step.tiers || jsonx.MarshalString(caps.Val("reasoningLevels")) != `["high"]` {
			t.Fatalf("sync %d: unexpected capabilities: %s", i+1, got)
		}
		if int(calls.Load()) != i+1 || writes != step.writes || updates != step.writes {
			t.Fatalf("sync %d: requests=%d writes=%d events=%d, want %d writes and events; catalog=%s", i+1, calls.Load(), writes, updates, step.writes, got)
		}
	}
}

func TestCatalogSyncGatewayHints(t *testing.T) {
	const stored = `[{"id":"m","capabilities":{"serviceTiers":["priority"],"reasoning":true,"reasoningLevels":["high"],"contextWindow":500000,"maxOutputTokens":51000}}]`
	for _, typ := range []string{"openai", "custom"} {
		var calls atomic.Int32
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			if calls.Add(1) == 1 {
				w.Write([]byte(`{"data":[{"id":"m"}]}`))
				return
			}
			w.Write([]byte(`{"data":[{"id":"m","service_tiers":[],"reasoning_levels":[],"context_length":300000,"max_completion_tokens":12000}]}`))
		})
		r.insert(t, map[string]any{"id": "gw", "type": typ, "baseURL": r.url, "availableModels": stored})
		g := &GatewayLimits{Service: r.svc}
		for _, hints := range [][]string{
			{`"serviceTiers":["priority"]`, `"reasoning":true`, `"reasoningLevels":["high"]`, `"contextWindow":500000`, `"maxOutputTokens":51000`},
			{`"serviceTiers":[]`, `"reasoningLevels":[]`, `"contextWindow":300000`, `"maxOutputTokens":12000`},
		} {
			g.syncCatalogs(t.Context(), false)
			got := r.stored(t, "gw")
			for _, want := range hints {
				if !strings.Contains(got, want) {
					t.Errorf("%s: expected %s in %s", typ, want, got)
					break
				}
			}
		}
	}
}

func TestCatalogSyncOpenCodeRows(t *testing.T) {
	const stored = `[{"id":"old"}]`
	for _, row := range []string{`null`, `{"id":" "}`, `{"modelId":1}`, `{"model_id":"m"}`} {
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			w.Write([]byte(`{"models":[{"modelId":"m","name":"First"},` + row + `]}`))
		})
		r.insert(t, map[string]any{"id": "go", "type": "opencode-go", "baseURL": r.url, "availableModels": stored})
		(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
		got := r.stored(t, "go")
		if row == `{"model_id":"m"}` {
			if strings.Count(got, `"id":"m"`) != 1 || !strings.Contains(got, `"name":"First"`) {
				t.Errorf("valid duplicate: %s", got)
			}
		} else if got != stored {
			t.Errorf("bad row %s replaced catalog: %s", row, got)
		}
	}
}

func TestCatalogSyncKeepsManualName(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(`{"data":[{"id":"model"}]}`))
	})
	r.insert(t, map[string]any{"id": "local", "type": "custom", "baseURL": r.url,
		"availableModels": `[{"id":"model","name":"Alias","isManual":true}]`})
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	got := r.stored(t, "local")
	if !strings.Contains(got, `"name":"Alias"`) || !strings.Contains(got, `"capabilities"`) {
		t.Fatalf("expected updated metadata without a rename: %s", got)
	}
}

// The coder takes the first available ACP model when no model is enabled.
func TestCatalogACPFallback(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(`{"data":[{"id":"new"},{"id":"chosen"}]}`))
	})
	r.insert(t, map[string]any{"id": "api", "type": "openai", "baseURL": r.url})
	r.insert(t, map[string]any{"id": "client", "type": "acp", "models": "[]", "acpCommand": "codex-acp", "acpApiProviderId": "api", "availableModels": `[{"id":"chosen"}]`})
	(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
	if got := r.stored(t, "client"); !strings.HasPrefix(got, `[{"id":"chosen"`) || !strings.Contains(got, `"new"`) {
		t.Fatal(got)
	}
}

// An empty catalog meant "default"; a removed first model was still the coder's choice.
func TestCatalogDoesNotSelectACPModel(t *testing.T) {
	for _, previous := range []string{"default", "withdrawn"} {
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			w.Write([]byte(`{"data":[{"id":"new"}]}`))
		})
		r.insert(t, map[string]any{"id": "api", "type": "openai", "baseURL": r.url})
		stored := "[]"
		if previous != "default" {
			stored = `[{"id":"withdrawn"}]`
		}
		r.insert(t, map[string]any{"id": "client", "type": "acp", "acpCommand": "codex-acp", "acpApiProviderId": "api", "availableModels": stored})
		for range 2 {
			(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
			if got := r.stored(t, "client"); !strings.Contains(got, `"id":"new"`) || !strings.Contains(got, `"acpFallbackModelId":"`+previous+`"`) {
				t.Errorf("lost %s: %s", previous, got)
			}
		}
		w, err := r.do(t, "PUT", "/api/providers/client/models", `{"models":[],"availableModels":[{"id":"new","acpFallbackModelId":"injected","providerOptions":{"x":1}}]}`)
		if err != nil || w.Code != 200 || !strings.Contains(r.stored(t, "client"), `"acpFallbackModelId":"`+previous+`"`) {
			t.Fatalf("options PUT changed fallback: %v %s", err, w.Body.String())
		}
		r.svc.Bridge = nodebridge.New(nil, "")
		if code, _ := r.fetchModels(t, "client"); code != 200 || strings.Contains(r.stored(t, "client"), "acpFallbackModelId") {
			t.Fatal("manual fetch must restore the normal catalog order")
		}
	}
}

// A Go PUT must reach a Node-owned clock without starting a second catalog reader.
func TestForwardMagpieWrite(t *testing.T) {
	seen := make(chan string, 2)
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		seen <- req.URL.Path + ":" + string(body)
		w.Write([]byte(`{"ok":true}`))
	})
	r.svc.Bridge = nodebridge.New(func() string { return strings.TrimPrefix(r.url, "http://") }, "fixture")
	r.insert(t, map[string]any{"id": "magpie", "type": "custom", "baseURL": r.url})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.svc.ForwardMagpieChanges(ctx)
	}()
	if w, err := r.do(t, "PUT", "/api/providers/magpie", `{"name":"Changed"}`); err != nil || w.Code != 200 {
		t.Fatalf("PUT: %v %v", w, err)
	}
	select {
	case got := <-seen:
		if got != `/__alma_go/providers-written:{"magpieChanged":true}` {
			t.Fatal(got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification")
	}
	cancel()
	<-done
}

// The owner must quiesce even when a provider has sent headers but no body.
func TestCatalogStopDuringRead(t *testing.T) {
	entered := make(chan struct{})
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		w.(http.Flusher).Flush()
		close(entered)
		<-req.Context().Done()
	})
	r.insert(t, map[string]any{"id": "slow", "type": "custom", "baseURL": r.url})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&GatewayLimits{Service: r.svc, First: time.Millisecond}).Run(ctx, nil)
	}()
	select {
	case <-entered:
		cancel()
	case <-time.After(3 * time.Second):
		t.Fatal("no request")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("catalog reader outlived shutdown")
	}
}

// A damaged secondary list cannot retire the last known embedder.
func TestCatalogEmbeddingPages(t *testing.T) {
	for _, suffix := range []string{`,null]}`, `,{"id":" "}]}`, `],"has_more":true}`, `],"nextPageToken":"more"}`, `]}`} {
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Query().Get("kind") == "embedding" {
				if suffix == "]}" {
					w.WriteHeader(http.StatusPartialContent)
				}
				w.Write([]byte(`{"data":[{"id":"partial","kind":"embedding"}` + suffix))
				return
			}
			w.Write([]byte(`{"data":[{"id":"chat"}]}`))
		})
		r.insert(t, map[string]any{"id": "magpie", "type": "custom", "baseURL": r.url, "availableModels": `[{"id":"old","capabilities":{"embedding":true}}]`})
		for _, manual := range []bool{false, true} {
			if manual {
				r.svc.Bridge = nodebridge.New(nil, "")
				r.fetchModels(t, "magpie")
			} else {
				(&GatewayLimits{Service: r.svc}).syncCatalogs(t.Context(), false)
			}
			if got := r.stored(t, "magpie"); !strings.Contains(got, `"old"`) || strings.Contains(got, `"partial"`) {
				t.Errorf("%s manual=%v: %s", suffix, manual, got)
			}
		}
	}
}
