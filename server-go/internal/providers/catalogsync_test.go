package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/nodebridge"
)

func check(t *testing.T, ok bool, args ...any) {
	t.Helper()
	if !ok {
		t.Fatal(args...)
	}
}

func assertHas(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		check(t, strings.Contains(got, w), "missing", w, "in", got)
	}
}

func catalogRig(t *testing.T, handler http.HandlerFunc) *rig {
	t.Helper()
	r := newRig(t)
	r.svc.Caps, r.svc.Bridge, r.up.handle = &modelcaps.Catalog{}, nil, handler
	return r
}

func jsonRig(t *testing.T, body string) *rig {
	t.Helper()
	return catalogRig(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) })
}

func seqRig(t *testing.T, bodies ...string) (*rig, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	return catalogRig(t, func(w http.ResponseWriter, _ *http.Request) {
		i := int(calls.Add(1)) - 1
		w.Write([]byte(bodies[min(i, len(bodies)-1)]))
	}), &calls
}

func addProv(t *testing.T, r *rig, id, typ string, kv ...any) {
	t.Helper()
	m := map[string]any{"id": id, "type": typ}
	if typ != "acp" {
		m["baseURL"] = r.url
	}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	r.insert(t, m)
}

func syncCatalog(t *testing.T, r *rig, id string) {
	t.Helper()
	g := &GatewayLimits{Service: r.svc}
	if id == "" {
		g.syncCatalogs(t.Context(), false)
	} else {
		g.syncCatalog(t.Context(), r.db, snapshotCatalog(t.Context(), r.db, id), nil)
	}
}

func manualFetch(t *testing.T, r *rig, id string) (int, *jsonx.Object) {
	t.Helper()
	r.svc.Bridge = nodebridge.New(nil, "")
	return r.fetchModels(t, id)
}

func runMode(t *testing.T, r *rig, id string, manual bool) {
	t.Helper()
	if manual {
		code, _ := manualFetch(t, r, id)
		check(t, code == 200, code)
		return
	}
	syncCatalog(t, r, "")
}

func runAsync(fn func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return done
}

func runGatedSync(t *testing.T, onOther http.HandlerFunc, setup, whilePaused func(*rig)) *rig {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/gate/models" {
			close(entered)
			<-release
			w.Write([]byte(`{"data":[{"id":"fresh"}]}`))
			return
		}
		onOther(w, req)
	})
	setup(r)
	done := runAsync(func() { syncCatalog(t, r, "") })
	<-entered
	whilePaused(r)
	close(release)
	<-done
	return r
}

func syncGatewayCatalog(t *testing.T, stored, items string) string {
	t.Helper()
	r := jsonRig(t, `{"data":`+items+`}`)
	addProv(t, r, "gw", "custom", "availableModels", stored)
	syncCatalog(t, r, "")
	return r.stored(t, "gw")
}

func TestCatalogRedirectsAndDowngrade(t *testing.T) {
	var crossed, local, secure atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
		addProv(t, r, id, "custom", "apiFormat", "anthropic", "apiKey", "fixture", "baseURL", r.url+"/"+id+"/v1", "customHeaders", `{"X-Tenant":"private","x-goog-api-key":"fixture"}`)
	}
	syncCatalog(t, r, "")
	check(t, crossed.Load() == 0 && local.Load() == 1 && strings.Contains(r.stored(t, "safe"), `"local"`) && r.stored(t, "unsafe") == "[]", local.Load(), crossed.Load())
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		secure.Add(1)
		http.Redirect(w, req, other.URL, http.StatusTemporaryRedirect)
	}))
	defer tlsSrv.Close()
	client := tlsSrv.Client()
	client.CheckRedirect = checkCatalogRedirect
	res, err := client.Get(tlsSrv.URL + "/models")
	check(t, err == nil, err)
	res.Body.Close()
	check(t, secure.Load() == 1 && crossed.Load() == 0 && res.StatusCode == http.StatusTemporaryRedirect, secure.Load(), crossed.Load(), res.StatusCode)
}

func TestCatalogGatewayPersistence(t *testing.T) {
	bodies := []string{
		`{"data":[{"id":"gpt-4o","context_window":321000,"max_output_tokens":6000,"service_tiers":["priority"],"reasoning_levels":["high"]}]}`,
		`{"data":[{"id":"gpt-4o","max_output_tokens":7000}]}`,
	}
	for _, manual := range []bool{true, false} {
		t.Run(map[bool]string{true: "manual", false: "scheduled"}[manual], func(t *testing.T) {
			var calls atomic.Int32
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				check(t, req.RequestURI == "/tenant/v1/models" && req.Header.Get("X-Tenant") == "tenant" && req.Header.Get("Authorization") == "Bearer k", req.RequestURI)
				w.Write([]byte(bodies[calls.Add(1)-1]))
			})
			addProv(t, r, "gw", "openai", "apiKey", "k", "baseURL", r.url+"/tenant/v1///", "customHeaders", `{"X-Tenant":"tenant"}`, "availableModels", `[{"id":"gpt-4o","name":"My name","isManual":true,"apiFormat":"anthropic"},{"id":"saved","extraBody":{"a":1}},{"id":"gone"}]`)
			for range 2 {
				runMode(t, r, "gw", manual)
			}
			got := r.stored(t, "gw")
			assertHas(t, got, `"name":"My name"`, `"isManual":true`, `"apiFormat":"anthropic"`, `"capabilities"`, `"id":"saved"`, `"contextWindow":321000`, `"maxOutputTokens":7000`, `"serviceTiers":["priority"]`, `"reasoningLevels":["high"]`)
			check(t, !strings.Contains(got, `"gone"`), got)
		})
	}
}

func TestManualLinkedDestination(t *testing.T) {
	row := jsonx.NewObject()
	row.Set("type", "zai-coding-plan")
	row.Set("apiKey", "fixture")
	urls, _, err := linkedCatalogRequest("claude-code-acp", row)
	check(t, err == nil && len(urls) == 1 && urls[0] == "https://api.z.ai/api/coding/paas/v4/models", urls, err)
	for _, tc := range []struct{ typ, base, path string }{
		{"zai-coding-plan", "/zai/", "/zai/models"}, {"custom", "", ""}, {"custom", "/tenant/v1/", "/tenant/v1/models"},
		{"anthropic", "/tenant", "/tenant/v1/models"}, {"anthropic", "/tenant/v1/", "/tenant/v1/models"},
	} {
		t.Run(tc.typ+tc.base, func(t *testing.T) {
			var calls atomic.Int32
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				check(t, req.URL.Path == tc.path && (tc.typ != "anthropic" || req.Header.Get("x-api-key") == "fixture") && (tc.typ != "zai-coding-plan" || req.Header.Get("Authorization") == "Bearer fixture"), req.URL.Path)
				w.Write([]byte(`{"data":[{"id":"listed"}]}`))
			})
			base := ""
			if tc.base != "" {
				base = r.url + tc.base
			}
			addProv(t, r, "api", tc.typ, "baseURL", base, "apiKey", "fixture")
			addProv(t, r, "agent", "acp", "acpCommand", "claude-code-acp", "acpApiProviderId", "api")
			code, _ := manualFetch(t, r, "agent")
			wantCode, wantCalls := 200, int32(1)
			if tc.path == "" {
				wantCode, wantCalls = 502, 0
			}
			check(t, calls.Load() == wantCalls && code == wantCode && (tc.path == "" && r.stored(t, "agent") == "[]" || strings.Contains(r.stored(t, "agent"), `"listed"`)), calls.Load(), code)
		})
	}
}

func TestManualLinkedAndConcurrentConflicts(t *testing.T) {
	const edited = `[{"id":"saved","providerOptions":{"x":1}}]`
	for _, tc := range []struct {
		name, target, query, want string
		manual                    bool
	}{
		{"linked disabled", "agent", `UPDATE providers SET enabled=0 WHERE id='api'`, "[]", true},
		{"concurrent PUT", "gw", `UPDATE providers SET available_models='` + edited + `' WHERE id='gw'`, edited, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r *rig
			r = catalogRig(t, func(w http.ResponseWriter, _ *http.Request) {
				_, err := r.db.Exec(tc.query)
				check(t, err == nil, err)
				w.Write([]byte(`{"data":[{"id":"stale"}]}`))
			})
			if tc.manual {
				addProv(t, r, "api", "custom")
				addProv(t, r, "agent", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "api")
				code, _ := manualFetch(t, r, tc.target)
				check(t, code == 409, code)
			} else {
				addProv(t, r, "gw", "custom")
				syncCatalog(t, r, "")
			}
			check(t, r.stored(t, tc.target) == tc.want, r.stored(t, tc.target))
		})
	}
}

func TestCatalogSourceIdentityAndBoot(t *testing.T) {
	t.Run("shared wire response per key", func(t *testing.T) {
		var calls atomic.Int32
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			calls.Add(1)
			w.Write([]byte(`{"data":[{"id":"` + req.Header.Get("Authorization") + `"}]}`))
		})
		addProv(t, r, "api", "openai", "apiKey", "api")
		addProv(t, r, "other", "openai", "apiKey", "other")
		addProv(t, r, "client", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "api")
		syncCatalog(t, r, "")
		check(t, calls.Load() == 2 && strings.Contains(r.stored(t, "api"), "Bearer api") && strings.Contains(r.stored(t, "client"), "Bearer api") && strings.Contains(r.stored(t, "other"), "Bearer other"), calls.Load())
	})
	t.Run("runs without node", func(t *testing.T) {
		var calls atomic.Int32
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			calls.Add(1)
			check(t, req.URL.Path == "/models", req.URL.Path)
			w.Write([]byte(`{"data":[{"id":"new"},{"id":"old","native_endpoints":["/v1/chat/completions"]}]}`))
		})
		addProv(t, r, "gw", "custom", "models", `["old"]`, "availableModels", `[{"id":"old","apiFormat":"openai-responses"},{"id":"saved","capabilityOverrides":{"contextWindow":400000}}]`)
		addProv(t, r, "off", "openai", "enabled", 0, "baseURL", r.url+"/off")
		ctx, cancel := context.WithCancel(t.Context())
		done := runAsync(func() { (&GatewayLimits{Service: r.svc, First: time.Millisecond, Every: time.Hour}).Run(ctx, nil) })
		defer func() { cancel(); <-done }()
		for end := time.Now().Add(3 * time.Second); !strings.Contains(r.stored(t, "gw"), `"id":"new"`); time.Sleep(5 * time.Millisecond) {
			check(t, !time.Now().After(end), r.stored(t, "gw"))
		}
		cancel()
		<-done
		var enabled string
		check(t, r.db.QueryRow(`SELECT models FROM providers WHERE id = 'gw'`).Scan(&enabled) == nil, "scan")
		got := r.stored(t, "gw")
		check(t, calls.Load() == 1 && enabled == `["old"]` && !strings.Contains(got, "openai-responses") && strings.Contains(got, `"contextWindow":400000`), calls.Load(), enabled, got)
	})
}

func TestCatalogSyncRejectsIncompleteLists(t *testing.T) {
	const old = `[{"id":"old"},{"id":"embed","capabilities":{"embedding":true}}]`
	for _, tc := range []struct{ id, typ, key string }{
		{"magpie", "custom", "single"}, {"fallback", "deepseek", "single"}, {"partial", "openrouter", "single"},
		{"paged", "anthropic", "single"}, {"keys", "openai", "one,two"},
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
			addProv(t, r, tc.id, tc.typ, "apiKey", tc.key, "availableModels", old)
			syncCatalog(t, r, "")
			check(t, requests.Load() > 0 && r.stored(t, tc.id) == old, requests.Load(), r.stored(t, tc.id))
		})
	}
}

func TestCatalogSyncRejectsPartialPages(t *testing.T) {
	for _, typ := range []string{"moonshot", "volcengine", "opencode-go", "acp"} {
		for _, tc := range []struct {
			name, fields string
			status       int
		}{
			{"has_more", `"has_more":true`, 200}, {"nextPageToken", `"nextPageToken":"more"`, 200},
			{"partial", `"has_more":false`, http.StatusPartialContent}, {"complete", `"has_more":false,"nextPageToken":""`, 200},
		} {
			t.Run(typ+"/"+tc.name, func(t *testing.T) {
				var calls atomic.Int32
				r := catalogRig(t, func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					w.WriteHeader(tc.status)
					w.Write([]byte(`{"data":[{"id":"new"}],` + tc.fields + `}`))
				})
				if typ == "acp" {
					addProv(t, r, "api", "custom")
					addProv(t, r, "target", "acp", "acpCommand", "claude-code-acp", "acpApiProviderId", "api", "availableModels", `[{"id":"old"}]`)
				} else {
					addProv(t, r, "target", typ, "availableModels", `[{"id":"old"}]`)
				}
				syncCatalog(t, r, "target")
				got := r.stored(t, "target")
				check(t, calls.Load() == 1 && (tc.name == "complete" && strings.Contains(got, `"id":"new"`) || tc.name != "complete" && got == `[{"id":"old"}]`), calls.Load(), got)
			})
		}
	}
}

func TestCatalogSyncLinkedOpenRouterAndACP(t *testing.T) {
	for _, cmd := range []string{"claude-code-acp", "codex-acp"} {
		t.Run(cmd, func(t *testing.T) {
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				check(t, req.Method == http.MethodGet && req.RequestURI == "/tenant/v1/models" && req.Header.Get("Authorization") == "Bearer fixture", req.Method, req.RequestURI)
				w.Write([]byte(`{"data":[{"id":"tenant-model"}]}`))
			})
			port := strings.TrimPrefix(r.url, "http://127.0.0.1:")
			_, err := r.db.Exec(`INSERT INTO app_settings (id, settings_data) VALUES ('default', ?)`, `{"network":{"retryAttempts":0,"proxy":{"enabled":true,"host":"127.0.0.1","port":`+port+`}}}`)
			check(t, err == nil, err)
			addProv(t, r, "api", "openrouter", "baseURL", r.url+"/tenant/v1/", "apiKey", "fixture")
			addProv(t, r, "client", "acp", "acpCommand", cmd, "acpApiProviderId", "api")
			syncCatalog(t, r, "client")
			assertHas(t, r.stored(t, "client"), `"id":"tenant-model"`)
		})
	}
	r := jsonRig(t, `{"data":[{"id":"agent"},{"id":"new"}]}`)
	addProv(t, r, "api", "custom")
	addProv(t, r, "client", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "api", "availableModels", `[{"id":"agent","capabilities":{"acpEffortLevels":["high"],"acpFastMode":true,"acpUltrafast":false}}]`)
	syncCatalog(t, r, "client")
	assertHas(t, r.stored(t, "client"), `"id":"new"`, `"acpEffortLevels":["high"]`, `"acpFastMode":true`, `"acpUltrafast":false`)
}

func TestCatalogSharedResponseBeforeManualFetch(t *testing.T) {
	for _, replay := range []bool{false, true} {
		t.Run(map[bool]string{false: "changed", true: "unchanged"}[replay], func(t *testing.T) {
			var requests atomic.Int32
			r := runGatedSync(t, func(w http.ResponseWriter, _ *http.Request) {
				body := `{"data":[{"id":"earlier"}]}`
				if requests.Add(1) > 1 {
					body = `{"data":[{"id":"manual"}]}`
				}
				w.Write([]byte(body))
			}, func(r *rig) {
				addProv(t, r, "a", "openai")
				addProv(t, r, "gate", "openai", "baseURL", r.url+"/gate")
				addProv(t, r, "b", "openai")
				if replay {
					requests.Store(1)
					runMode(t, r, "b", true)
					check(t, strings.Contains(r.stored(t, "b"), `"manual"`), r.stored(t, "b"))
					requests.Store(0)
					_, err := r.db.Exec(`CREATE TRIGGER no_replay BEFORE UPDATE OF available_models ON providers WHEN NEW.id='b' AND NEW.available_models=OLD.available_models BEGIN SELECT RAISE(ABORT, 'redundant write'); END`)
					check(t, err == nil, err)
				}
			}, func(r *rig) {
				check(t, strings.Contains(r.stored(t, "a"), `"earlier"`), "first catalog not committed")
				runMode(t, r, "b", true)
				check(t, strings.Contains(r.stored(t, "b"), `"manual"`), r.stored(t, "b"))
			})
			check(t, strings.Contains(r.stored(t, "b"), `"manual"`) && requests.Load() == 2, r.stored(t, "b"), requests.Load())
		})
	}
}

func TestCatalogRechecksQueueBeforeHTTP(t *testing.T) {
	var stale atomic.Int32
	r := runGatedSync(t, func(w http.ResponseWriter, _ *http.Request) {
		stale.Add(1)
		w.Write([]byte(`{"data":[{"id":"fresh"}]}`))
	}, func(r *rig) {
		for _, id := range []string{"gate", "disabled", "changed", "source"} {
			addProv(t, r, id, "openai", "baseURL", r.url+"/"+id)
		}
		addProv(t, r, "agent", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "source")
	}, func(r *rig) {
		for id, body := range map[string]string{"disabled": `{"enabled":false}`, "changed": `{"apiKey":"replacement"}`, "source": `{"enabled":false}`} {
			w, err := r.do(t, "PUT", "/api/providers/"+id, body)
			check(t, err == nil && w.Code == 200, id, err, w.Code)
		}
	})
	check(t, stale.Load() == 0 && strings.Contains(r.stored(t, "gate"), `"fresh"`) && r.stored(t, "agent") == "[]", stale.Load(), r.stored(t, "gate"), r.stored(t, "agent"))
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
					check(t, req.URL.Query().Get("key") == key, "Google key mismatch")
				} else {
					check(t, req.Header.Get("anthropic-version") == "2023-06-01", "missing version")
				}
				check(t, req.URL.Path == "/tenant/v1/models" && (key == "a" || key == "b") && (cursor == "" || cursor == key+"+&/"), req.URL)
				body := `{"data":[{"id":"` + key + `2"}],"has_more":false}`
				if typ == "google" && cursor == "" {
					body = `{"models":[{"name":"models/` + key + `1"}],"nextPageToken":"` + key + `+&/"}`
				} else if typ == "google" {
					body = `{"models":[{"name":"models/` + key + `2"}]}`
				} else if cursor == "" {
					body = `{"data":[{"id":"` + key + `+&/"}],"has_more":true,"last_id":"` + key + `+&/"}`
				}
				w.Write([]byte(body))
			})
			switch typ {
			case "linked":
				addProv(t, r, "src", "anthropic", "apiKey", "a,b", "baseURL", r.url+"/tenant/v1")
				addProv(t, r, "target", "acp", "acpCommand", "claude-code-acp", "acpApiProviderId", "src")
			case "custom":
				addProv(t, r, "target", typ, "baseURL", r.url+"/tenant/v1", "apiKey", "a,b", "apiFormat", "anthropic")
			default:
				addProv(t, r, "target", typ, "baseURL", r.url+"/tenant/v1", "apiKey", "a,b")
			}
			syncCatalog(t, r, "")
			assertHas(t, r.stored(t, "target"), `"a2"`, `"b2"`)
			code, out := manualFetch(t, r, "target")
			ids, _ := out.Val("data").([]any)
			check(t, code == 200 && len(ids) == 4 && ids[1] == "a2" && ids[3] == "b2" && calls.Load() == 8, code, ids, calls.Load())
		})
	}
}

func TestCatalogContinuationGuards(t *testing.T) {
	const page1 = `{"data":[{"id":"next"}],"has_more":true,"last_id":"next"}`
	for _, body := range []string{page1, `{"data":[null]}`, `{"data":[]}`, `{"data":[{"id":"bad"}],"nextPageToken":"other"}`} {
		r, calls := seqRig(t, page1, body)
		addProv(t, r, "api", "anthropic", "availableModels", `[{"id":"old"}]`)
		syncCatalog(t, r, "")
		check(t, r.stored(t, "api") == `[{"id":"old"}]` && calls.Load() == 2, body, calls.Load())
	}
	for _, limit := range []int32{2, 100} {
		ctx, cancel := context.WithCancel(t.Context())
		var calls atomic.Int32
		r := catalogRig(t, func(w http.ResponseWriter, _ *http.Request) {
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
		addProv(t, r, "api", "google", "availableModels", `[{"id":"old"}]`)
		(&GatewayLimits{Service: r.svc}).syncCatalogs(ctx, false)
		cancel()
		check(t, r.stored(t, "api") == `[{"id":"old"}]` && calls.Load() == limit, limit, calls.Load())
	}
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("x-api-key") == "a" {
			w.Write([]byte(`{"data":[{"id":"first"}]}`))
		} else if req.URL.Query().Get("after_id") == "next" {
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.Write([]byte(page1))
		}
	})
	addProv(t, r, "api", "anthropic", "apiKey", "a,b", "availableModels", `[{"id":"old"}]`)
	code, out := manualFetch(t, r, "api")
	check(t, calls.Load() == 3 && code >= 400 && r.stored(t, "api") == `[{"id":"old"}]`, code, jsonx.MarshalString(out), calls.Load())
}

func TestCatalogManualFormatAfterPut(t *testing.T) {
	r, calls := seqRig(t,
		`{"data":[{"id":"auto","native_endpoints":["/responses"]},{"id":"legacy"}]}`,
		`{"data":[{"id":"auto","native_endpoints":["/chat/completions"]},{"id":"legacy"}]}`,
	)
	addProv(t, r, "gw", "custom", "availableModels", `[{"id":"auto","isManual":true},{"id":"legacy","isManual":true,"apiFormat":"openai-responses"}]`)
	runMode(t, r, "gw", true)
	check(t, strings.Count(r.stored(t, "gw"), `"openai-responses"`) == 2, r.stored(t, "gw"))
	r.svc.Bridge = nil
	w, err := r.do(t, "PUT", "/api/providers/gw/models", `{"models":[],"availableModels":[{"id":"auto","isManual":true,"apiFormat":"openai-responses"},{"id":"legacy","isManual":true,"apiFormatDetected":true}]}`)
	check(t, err == nil && w.Code == 200, err, w.Code)
	syncCatalog(t, r, "")
	before, after, _ := strings.Cut(r.stored(t, "gw"), `"id":"legacy"`)
	check(t, !strings.Contains(before, "apiFormat") && strings.Contains(after, `"apiFormat":"openai-responses"`) && calls.Load() == 2, r.stored(t, "gw"))
}

func TestCatalogPreviewsAndLinkedKeys(t *testing.T) {
	r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/ds/models" {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else if req.URL.Path == "/images/models" || strings.HasPrefix(req.URL.Path, "/offline/") {
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.Write([]byte(`{"data":[{"id":"chat"}]}`))
		}
	})
	for _, tc := range []struct {
		id, typ, path, wantData string
		warn                    bool
	}{
		{"ds", "deepseek", "/ds", "deepseek-", false},
		{"or", "openrouter", "", `["chat"]`, true},
		{"or2", "openrouter", "/offline", "", false},
	} {
		addProv(t, r, tc.id, tc.typ, "baseURL", r.url+tc.path, "availableModels", `[{"id":"old"}]`)
		code, out := manualFetch(t, r, tc.id)
		data := jsonx.MarshalString(out.Val("data"))
		check(t, code == 200 && out.Val("preview") == true && out.Has("warning") == tc.warn && strings.Contains(data, tc.wantData) && r.stored(t, tc.id) == `[{"id":"old"}]`, tc.id, jsonx.MarshalString(out))
	}
	for _, typ := range []string{"custom", "openai"} {
		t.Run("linked/"+typ, func(t *testing.T) {
			var calls atomic.Int32
			var partial atomic.Bool
			r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if req.Header.Get("Authorization") == "Bearer one" {
					w.Write([]byte(`{"data":[{"id":"shared"},{"id":"first"}]}`))
				} else if req.Header.Get("Authorization") == "Bearer two" && !partial.Load() {
					w.Write([]byte(`{"data":[{"id":"second"},{"id":"shared"}]}`))
				} else {
					w.WriteHeader(http.StatusUnauthorized)
				}
			})
			addProv(t, r, "api", typ, "baseURL", r.url+"/v1", "apiKey", "one,two")
			addProv(t, r, "agent", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "api")
			syncCatalog(t, r, "agent")
			check(t, calls.Load() == 0, "timer requested multi-key link")
			code, out := manualFetch(t, r, "agent")
			full := r.stored(t, "agent")
			check(t, code == 200 && !out.Has("preview") && jsonx.MarshalString(out.Val("data")) == `["shared","first","second"]` && calls.Load() == 2 && strings.Contains(full, `"second"`), jsonx.MarshalString(out))
			partial.Store(true)
			code, out = manualFetch(t, r, "agent")
			check(t, code == 200 && out.Val("preview") == true && jsonx.Truthy(out.Val("warning")) && jsonx.MarshalString(out.Val("data")) == `["shared","first"]` && calls.Load() == 4 && r.stored(t, "agent") == full, jsonx.MarshalString(out))
		})
	}
}

func TestCatalogSyncSettingsHintsAndRows(t *testing.T) {
	const dup = `[{"id":"m","name":"Alias","isManual":true,"capabilityOverrides":{"contextWindow":400000,"vision":false,"pricing":{"input":0}},"extraBody":"first"},{"id":"m","name":"Other","capabilityOverrides":{"vision":true,"streaming":true,"pricing":{"input":9,"output":8}},"providerOptions":{"effort":"high"},"extraBody":"second"},{"id":"m","customHeaders":"headers"}]`
	for _, id := range []string{"m", "other"} {
		got := syncGatewayCatalog(t, dup, `[{"id":"`+id+`"}]`)
		check(t, strings.Count(got, `"id":"m"`) == 1 && !strings.Contains(got, `"vision":true`), id, got)
		assertHas(t, got, `"name":"Alias"`, `"isManual":true`, `"contextWindow":400000`, `"vision":false`, `"input":0`, `"output":8`, `"streaming":true`, `"effort":"high"`, `"extraBody":"first"`, `"customHeaders":"headers"`)
	}
	got := syncGatewayCatalog(t, `[{"id":"m","customHeaders":null,"extraBody":null,"imageGenerationMode":null},{"id":"m","customHeaders":"old","extraBody":"old","imageGenerationMode":"async"}]`, `[{"id":"m"}]`)
	m := modelOf(t, got, "m")
	for _, key := range []string{"customHeaders", "extraBody", "imageGenerationMode"} {
		check(t, m != nil && m.Has(key) && m.Val(key) == nil, key, got)
	}
	imgGot := syncGatewayCatalog(t,
		`[{"id":"unspecified","capabilities":{"imageOutput":true}},{"id":"chat","capabilities":{"imageOutput":true}},{"id":"nested","capabilities":{"imageOutput":true}},{"id":"flat","capabilities":{"imageOutput":true}},{"id":"draw","capabilities":{"imageOutput":false}},{"id":"text","capabilities":{"imageOutput":false}}]`,
		`[{"id":"unspecified","modalities":{"input":["text"]}},{"id":"chat","kind":"chat"},{"id":"nested","modalities":{"output":["text"]}},{"id":"flat","output_modalities":[]},{"id":"draw","kind":"image"},{"id":"text"}]`)
	for id, want := range map[string]bool{"unspecified": true, "chat": false, "nested": false, "flat": false, "draw": true, "text": false} {
		check(t, capsOf(t, imgGot, id).Val("imageOutput") == want, id, want)
	}
	const hintStored = `[{"id":"m","capabilities":{"serviceTiers":["priority"],"reasoning":true,"reasoningLevels":["high"],"contextWindow":500000,"maxOutputTokens":51000}}]`
	for _, typ := range []string{"openai", "custom"} {
		r, _ := seqRig(t, `{"data":[{"id":"m"}]}`, `{"data":[{"id":"m","service_tiers":[],"reasoning_levels":[],"context_length":300000,"max_completion_tokens":12000}]}`)
		addProv(t, r, "gw", typ, "availableModels", hintStored)
		for _, wants := range [][]string{
			{`"serviceTiers":["priority"]`, `"reasoning":true`, `"reasoningLevels":["high"]`, `"contextWindow":500000`, `"maxOutputTokens":51000`},
			{`"serviceTiers":[]`, `"reasoningLevels":[]`, `"contextWindow":300000`, `"maxOutputTokens":12000`},
		} {
			syncCatalog(t, r, "")
			assertHas(t, r.stored(t, "gw"), wants...)
		}
	}
	for _, row := range []string{`null`, `{"id":" "}`, `{"modelId":1}`, `{"model_id":"m"}`} {
		r := jsonRig(t, `{"models":[{"modelId":"m","name":"First"},`+row+`]}`)
		addProv(t, r, "go", "opencode-go", "availableModels", `[{"id":"old"}]`)
		syncCatalog(t, r, "")
		got := r.stored(t, "go")
		check(t, row == `{"model_id":"m"}` && strings.Count(got, `"id":"m"`) == 1 && strings.Contains(got, `"name":"First"`) || row != `{"model_id":"m"}` && got == `[{"id":"old"}]`, row, got)
	}
}

func TestCatalogSyncEmbeddingSupplement(t *testing.T) {
	const next = `{"id":"new","kind":"embedding"}`
	for _, tc := range []struct {
		body    string
		status  int
		want    string
		bothMod bool
	}{
		{`{"data":[{"id":"drawer","kind":"image"},` + next + `,{"kind":"embedding"}]}`, 200, "old", false},
		{`{"data":[{"id":"drawer","kind":"image"},` + next + `,null]}`, 200, "old", true},
		{`{"data":[{"id":"drawer","kind":"image"},` + next + `,{"id":" ","kind":"embedding"}]}`, 200, "old", true},
		{`{"data":[` + next + `],"has_more":true}`, 200, "old", true},
		{`{"data":[` + next + `],"nextPageToken":"more"}`, 200, "old", true},
		{`{"data":[` + next + `]}`, http.StatusPartialContent, "old", true},
		{`{"data":[{"id":"drawer","kind":"image"},` + next + `,` + next + `]}`, 200, "new", false},
	} {
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Query().Get("kind") == "embedding" {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
				return
			}
			w.Write([]byte(`{"data":[{"id":"chat","magpie_label":"Chat"}]}`))
		})
		addProv(t, r, "magpie", "custom", "availableModels", `[{"id":"old","capabilities":{"embedding":true}}]`)
		for _, manual := range []bool{false, tc.bothMod} {
			runMode(t, r, "magpie", manual)
			got := r.stored(t, "magpie")
			check(t, len(mustParse(t, got).([]any)) == 2 && modelOf(t, got, "chat") != nil && capsOf(t, got, tc.want).Val("embedding") == true, tc.body, manual, got)
		}
	}
}

func TestCatalogSyncGatewayReplay(t *testing.T) {
	steps := []struct {
		tiers  string
		writes int
	}{
		{`["priority"]`, 1}, {`["priority"]`, 1}, {`["priority","default"]`, 2}, {`["default","priority"]`, 3}, {`["default","priority"]`, 3},
	}
	var calls atomic.Int32
	r := catalogRig(t, func(w http.ResponseWriter, _ *http.Request) {
		i := int(calls.Add(1)) - 1
		check(t, i < len(steps), "unexpected extra request")
		w.Write([]byte(`{"data":[{"id":"unknown","reasoning_levels":["high"],"service_tiers":` + steps[i].tiers + `}]}`))
	})
	addProv(t, r, "gw", "custom")
	_, err := r.db.Exec(`CREATE TABLE writes (id TEXT); CREATE TRIGGER log_catalog AFTER UPDATE OF available_models ON providers BEGIN INSERT INTO writes VALUES (NEW.id); END`)
	check(t, err == nil, err)
	ws := httptest.NewServer(r.svc.Channel)
	defer ws.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ws.URL, "http")+"/ws/providers", nil)
	check(t, err == nil, err)
	defer conn.CloseNow()
	updates := 0
	for i, step := range steps {
		runMode(t, r, "gw", i == len(steps)-1)
		r.svc.Channel.Broadcast([]byte("end"), nil)
		for {
			_, frame, err := conn.Read(ctx)
			check(t, err == nil, err)
			if string(frame) == "end" {
				break
			}
			ev := mustParse(t, string(frame))
			check(t, propOf(ev, "type") == "provider_updated" && propOf(propOf(ev, "data"), "id") == "gw", string(frame))
			updates++
		}
		var writes int
		check(t, r.db.QueryRow(`SELECT count(*) FROM writes`).Scan(&writes) == nil, "count")
		caps := capsOf(t, r.stored(t, "gw"), "unknown")
		check(t, jsonx.MarshalString(caps.Val("serviceTiers")) == step.tiers && jsonx.MarshalString(caps.Val("reasoningLevels")) == `["high"]` && int(calls.Load()) == i+1 && writes == step.writes && updates == step.writes, i+1, calls.Load(), writes, updates, step.writes)
	}
}

func TestCatalogACPFallback(t *testing.T) {
	r := jsonRig(t, `{"data":[{"id":"new"},{"id":"chosen"}]}`)
	addProv(t, r, "api", "openai")
	addProv(t, r, "client", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "api", "models", "[]", "availableModels", `[{"id":"chosen"}]`)
	syncCatalog(t, r, "")
	check(t, strings.HasPrefix(r.stored(t, "client"), `[{"id":"chosen"`) && strings.Contains(r.stored(t, "client"), `"new"`), r.stored(t, "client"))
	for _, previous := range []string{"default", "withdrawn"} {
		r := jsonRig(t, `{"data":[{"id":"new"}]}`)
		addProv(t, r, "api", "openai")
		stored := "[]"
		if previous != "default" {
			stored = `[{"id":"withdrawn"}]`
		}
		addProv(t, r, "client", "acp", "acpCommand", "codex-acp", "acpApiProviderId", "api", "availableModels", stored)
		for range 2 {
			syncCatalog(t, r, "")
			assertHas(t, r.stored(t, "client"), `"id":"new"`, `"acpFallbackModelId":"`+previous+`"`)
		}
		w, err := r.do(t, "PUT", "/api/providers/client/models", `{"models":[],"availableModels":[{"id":"new","acpFallbackModelId":"injected","providerOptions":{"x":1}}]}`)
		check(t, err == nil && w.Code == 200 && strings.Contains(r.stored(t, "client"), `"acpFallbackModelId":"`+previous+`"`), err, w.Body.String())
		runMode(t, r, "client", true)
		check(t, !strings.Contains(r.stored(t, "client"), "acpFallbackModelId"), "manual fetch must restore order")
	}
}

func TestForwardMagpieWriteAndStopDuringRead(t *testing.T) {
	t.Run("forward magpie write", func(t *testing.T) {
		seen := make(chan string, 2)
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			body, err := io.ReadAll(req.Body)
			check(t, err == nil, err)
			seen <- req.URL.Path + ":" + string(body)
			w.Write([]byte(`{"ok":true}`))
		})
		r.svc.Bridge = nodebridge.New(func() string { return strings.TrimPrefix(r.url, "http://") }, "fixture")
		addProv(t, r, "magpie", "custom")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := runAsync(func() { r.svc.ForwardMagpieChanges(ctx) })
		w, err := r.do(t, "PUT", "/api/providers/magpie", `{"name":"Changed"}`)
		check(t, err == nil && w.Code == 200, w, err)
		select {
		case got := <-seen:
			check(t, got == `/__alma_go/providers-written:{"magpieChanged":true}`, got)
		case <-time.After(3 * time.Second):
			t.Fatal("no notification")
		}
		cancel()
		<-done
	})
	t.Run("stop during read", func(t *testing.T) {
		entered := make(chan struct{})
		r := catalogRig(t, func(w http.ResponseWriter, req *http.Request) {
			w.(http.Flusher).Flush()
			close(entered)
			<-req.Context().Done()
		})
		addProv(t, r, "slow", "custom")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := runAsync(func() { (&GatewayLimits{Service: r.svc, First: time.Millisecond}).Run(ctx, nil) })
		for _, ch := range []<-chan struct{}{entered, done} {
			select {
			case <-ch:
				cancel()
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for catalog reader")
			}
		}
	})
}
