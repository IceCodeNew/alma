package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/providers"
)

func TestProviderCatalogOwner(t *testing.T) {
	for _, key := range []string{"ALMA_NODE_GEN_READY", "ALMA_NODE_GEN_OWNER", "ALMA_NODE_GEN_REGISTRY", "ALMA_GO_LAZY_NODE", "ALMA_NODE_GEN_LAZY"} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct {
		name, routes, handoff string
		goOwner               bool
	}{
		{"default lazy boot", "", "", true},
		{"gateway handoff", "", "1", false},
		{"provider routes in Node", "-providers", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALMA_NODE_GEN_GATEWAY_LIMITS", tc.handoff)
			cfg := Config{DataDir: t.TempDir(), Routes: tc.routes, PublicPort: 3421}
			cfg.Child.Env = []string{providers.GatewayLimitsEnv + "=1"}
			s := New(cfg)
			childSkips := slices.Contains(s.nodeEnv, providers.GatewayLimitsEnv+"=1")
			// The internal kick is separate from client broadcasts; only the owner accepts it.
			if got := s.syncBroadcast("magpie-changed", []byte(`{}`)); got != tc.goOwner {
				t.Fatalf("accepted Magpie notification: %v, want %v", got, tc.goOwner)
			}
			if tc.goOwner {
				if !slices.Contains(s.nodeEnv, "ALMA_GO_CATALOG_URL=http://127.0.0.1:3421") {
					t.Fatal("missing catalog callback address")
				}
				listener := httptest.NewServer(s)
				defer listener.Close()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.URL+nodebridge.SyncBroadcastPath, strings.NewReader(`{"channel":"magpie-changed","message":"{}"}`))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set(nodebridge.SecretHeader, s.Secret)
				res, err := listener.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Fatalf("catalog callback: %s", res.Status)
				}
			}
			if s.catalogSyncGo != tc.goOwner || childSkips != tc.goOwner || s.Child.Lazy() != tc.goOwner {
				t.Fatalf("Go owner=%v child skips=%v lazy=%v", s.catalogSyncGo, childSkips, s.Child.Lazy())
			}
		})
	}
}
