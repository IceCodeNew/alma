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
			if s.syncBroadcast("magpie-changed", []byte(`{}`)) != tc.goOwner || s.catalogSyncGo != tc.goOwner || slices.Contains(s.nodeEnv, providers.GatewayLimitsEnv+"=1") != tc.goOwner || s.Child.Lazy() != tc.goOwner {
				t.Fatalf("Go owner=%v lazy=%v env=%v", s.catalogSyncGo, s.Child.Lazy(), s.nodeEnv)
			}
			if !tc.goOwner {
				return
			}
			if !slices.Contains(s.nodeEnv, "ALMA_GO_CATALOG_URL=http://127.0.0.1:3421") {
				t.Fatal("missing catalog callback address")
			}
			srv := httptest.NewServer(s)
			defer srv.Close()
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+nodebridge.SyncBroadcastPath, strings.NewReader(`{"channel":"magpie-changed","message":"{}"}`))
			req.Header.Set(nodebridge.SecretHeader, s.Secret)
			res, err := srv.Client().Do(req)
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("catalog callback: %v %v", err, res)
			}
			res.Body.Close()
		})
	}
}
