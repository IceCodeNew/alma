package server

import (
	"slices"
	"testing"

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
			cfg := Config{DataDir: t.TempDir(), Routes: tc.routes}
			cfg.Child.Env = []string{providers.GatewayLimitsEnv + "=1"}
			s := New(cfg)
			childSkips := slices.Contains(s.nodeEnv, providers.GatewayLimitsEnv+"=1")
			if s.catalogSyncGo != tc.goOwner || childSkips != tc.goOwner || s.Child.Lazy() != tc.goOwner {
				t.Fatalf("Go owner=%v child skips=%v lazy=%v", s.catalogSyncGo, childSkips, s.Child.Lazy())
			}
		})
	}
}
