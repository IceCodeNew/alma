package server

import (
	"os"

	"github.com/yetone/alma/server-go/internal/acproutes"
	"github.com/yetone/alma/server-go/internal/claudesub"
	"github.com/yetone/alma/server-go/internal/herdrtranscript"
	"github.com/yetone/alma/server-go/internal/quotas"
)

// quotas gathers what is left on each account, for the sidebar.
func (s *Server) quotas(claude *claudesub.Service, acp *acproutes.Service) *quotas.Service {
	home := func() string { h, _ := os.UserHomeDir(); return h }
	return &quotas.Service{Sources: []quotas.Source{
		quotas.Claude(home, claude.IsAuthenticated, claude.Quota),
		quotas.Codex(func() []string {
			return herdrtranscript.CodexHomes(home(), home(), os.Getenv("CODEX_HOME"), herdrtranscript.SeenCodexHomes())
		}),
		quotas.Agy(home, acp.ReadAgyUsage),
		quotas.Magpie(s.Providers.MagpieQuotaCards),
	}}
}
