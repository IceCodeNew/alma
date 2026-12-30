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

	"github.com/coder/websocket"
	"github.com/yetone/alma/server-go/internal/jsonx"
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
				(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, "target", false)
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
			(&GatewayLimits{Service: r.svc}).syncCatalog(t.Context(), r.db, "client", false)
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
	const stored = `[{"id":"m","name":"Alias","isManual":true,"capabilityOverrides":{"contextWindow":400000,"vision":false},"extraBody":"first"},
		{"id":"m","name":"Other","capabilityOverrides":{"vision":true,"streaming":true},"providerOptions":{"effort":"high"},"extraBody":"second"},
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
		for _, want := range []string{`"name":"Alias"`, `"isManual":true`, `"contextWindow":400000`, `"vision":false`, `"streaming":true`, `"effort":"high"`, `"extraBody":"first"`, `"customHeaders":"headers"`} {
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
		g.syncCatalogs(ctx, false)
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
