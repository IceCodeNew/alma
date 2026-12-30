package providers

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

var errCatalogChanged = errors.New("provider changed during model fetch")

// A timer skips a busy provider; an explicit fetch waits for its turn. Never
// hold the database write lock while talking to a provider.
func (s *Service) claimFetch(ctx context.Context, id string, wait bool) func() {
	for {
		s.mu.Lock()
		pending := s.fetching[id]
		if pending == nil {
			if s.fetching == nil {
				s.fetching = make(map[string]chan struct{})
			}
			s.fetching[id] = make(chan struct{})
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				close(s.fetching[id])
				delete(s.fetching, id)
				s.mu.Unlock()
			}
		}
		s.mu.Unlock()
		if !wait {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-pending:
		}
	}
}

func (g *GatewayLimits) syncCatalogs(ctx context.Context, magpieOnly bool) {
	db, err := g.Service.db()
	if err != nil {
		return
	}
	// Materialize IDs only. One corrupt catalog must not block every provider,
	// and the read cursor must close before any HTTP requests or writes.
	rows, err := db.QueryContext(ctx, `SELECT id FROM providers WHERE enabled = 1`)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" && !isPluginProvider(id) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	var responses sync.Map
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		g.syncCatalog(ctx, db, id, magpieOnly, &responses)
	}
}

// Only HTTP results are shared across a pass. Each target owns its deadline, snapshot and commit.
func (g *GatewayLimits) syncCatalog(ctx context.Context, db *sql.DB, id string, magpieOnly bool, responses *sync.Map) {
	s := g.Service
	release := s.claimFetch(ctx, id, false)
	if release == nil {
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, gatewayFetchLimit)
	defer cancel()
	row, err := providerByID(ctx, db, id)
	if err != nil || row == nil || row.Val("enabled") != true || (magpieOnly && !IsMagpieProviderRow(row)) {
		return
	}
	existing, err := catalogModelMap(row)
	if err != nil {
		return
	}
	// Only the reader differs from a manual fetch: cancel network work on
	// shutdown and reject synthetic lists. Writes use the shared service.
	reader := &Service{Caps: s.Caps, catalogOnly: true, responses: responses, fetch: &netFetcher{Catalog: true,
		DB: s.DB, Cancelable: true, ResolveSystemProxy: g.ResolveSystemProxy,
	}}
	list, linked := reader.liveCatalog(ctx, db, row)
	if len(list) == 0 || ctx.Err() != nil {
		return
	}
	for _, model := range list {
		if strings.TrimSpace(model.id) == "" {
			return
		}
	}
	next := mergeCatalog(row, existing, list)
	if enabled, _ := row.Val("models").([]any); linked != nil && len(enabled) == 0 {
		preserveACPFallback(row, next)
	}
	if jsonx.Equal(jsonx.Marshal(next), jsonx.Marshal(row.Val("availableModels"))) {
		return
	}
	if updated, err := s.storeAvailable(ctx, db, row, next, linked); err == nil && updated != nil {
		s.broadcast("provider_updated", updated)
	}
}

// With no enabled IDs the coder uses the first ACP row or "default". An automatic
// refresh can discover models, but only manual Fetch may replace that fallback.
func preserveACPFallback(row *jsonx.Object, next []any) {
	previous := "default"
	if old, _ := row.Val("availableModels").([]any); len(old) > 0 {
		if id, ok := firstTruthy(propOf(old[0], "acpFallbackModelId"), propOf(old[0], "id")).(string); ok && id != "" {
			previous = id
		}
	}
	for i, m := range next {
		if propOf(m, "id") == previous {
			copy(next[1:i+1], next[:i])
			next[0] = m
			return
		}
	}
	// Do not fabricate a selectable model for a missing fallback.
	next[0].(*jsonx.Object).Set("acpFallbackModelId", previous)
}

func (s *Service) liveCatalog(ctx context.Context, db *sql.DB, row *jsonx.Object) ([]fetched, *jsonx.Object) {
	typ, _ := row.Val("type").(string)
	switch typ {
	case "azure", "copilot", "claude-subscription":
		// Deployment suggestions and interactive OAuth are manual only.
		return nil, nil
	case "acp":
		return s.linkedCatalog(ctx, db, row)
	}
	key, ok := row.Val("apiKey").(string)
	base, valid := stringOrFalsy(row.Val("baseURL"))
	if !ok || !valid || !isASCII(base) {
		return nil, nil
	}
	list, warning, response, err := s.fetchEachKey(ctx, row, typ, key, base)
	if !completeList(list, warning, response, err) {
		return nil, nil
	}
	return list, nil
}

func completeList(list []fetched, warning string, response *early, err error) bool {
	return err == nil && response == nil && warning == "" && len(list) > 0
}

// A timer may read a linked HTTP catalog, never launch an agent or send a
// key to the agent's fallback endpoint for an unknown provider type.
func (s *Service) linkedCatalog(ctx context.Context, db *sql.DB, row *jsonx.Object) ([]fetched, *jsonx.Object) {
	cmd, _ := row.Val("acpCommand").(string)
	link, _ := row.Val("acpApiProviderId").(string)
	if link == "" || (cmd != "codex-acp" && cmd != "claude-code-acp") {
		return nil, nil
	}
	linked, err := providerByID(ctx, db, link)
	if err != nil || linked == nil || linked.Val("enabled") != true {
		return nil, nil
	}
	list, ok, err := s.acpLinkedModels(ctx, cmd, linked)
	if !ok || err != nil {
		return nil, nil
	}
	return uniqueFetched(list), linked
}
