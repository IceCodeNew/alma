package providers

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

const maxCatalogPages = 100

var errCatalogChanged = errors.New("provider changed during model fetch")

// Timers skip busy providers; manual fetches wait without holding the DB write lock during HTTP.
func (s *Service) claimFetch(ctx context.Context, id string, wait bool, pass *sync.Map) func() {
	for {
		s.mu.Lock()
		if pass != nil && s.queued[id] != pass {
			s.mu.Unlock()
			return nil
		}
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

type catalogTarget struct{ row, linked *jsonx.Object }

func (g *GatewayLimits) syncCatalogs(ctx context.Context, magpieOnly bool) {
	db, err := g.Service.db()
	if err != nil {
		return
	}
	// Read IDs only so one corrupt JSON row cannot block siblings.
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
	// Snapshot every consumer before the first HTTP read populates the pass cache.
	var targets []catalogTarget
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if t := snapshotCatalog(ctx, db, id); t.row != nil && (!magpieOnly || IsMagpieProviderRow(t.row)) {
			targets = append(targets, t)
		}
	}
	var responses sync.Map
	s := g.Service
	s.mu.Lock()
	if s.queued == nil {
		s.queued = make(map[string]*sync.Map)
	}
	for _, t := range targets {
		id, _ := t.row.Val("id").(string)
		s.queued[id] = &responses
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		maps.DeleteFunc(s.queued, func(_ string, pass *sync.Map) bool { return pass == &responses })
		s.mu.Unlock()
	}()
	for _, t := range targets {
		if ctx.Err() != nil {
			return
		}
		g.syncCatalog(ctx, db, t, &responses)
	}
}

func snapshotCatalog(ctx context.Context, db *sql.DB, id string) catalogTarget {
	row, err := providerByID(ctx, db, id)
	if err != nil || row == nil || row.Val("enabled") != true {
		return catalogTarget{}
	}
	target := catalogTarget{row: row}
	if link, _ := row.Val("acpApiProviderId").(string); row.Val("type") == "acp" && link != "" {
		target.linked, _ = providerByID(ctx, db, link)
	}
	return target
}

func (g *GatewayLimits) syncCatalog(ctx context.Context, db *sql.DB, target catalogTarget, responses *sync.Map) {
	s, row, linked := g.Service, target.row, target.linked
	id, _ := row.Val("id").(string)
	release := s.claimFetch(ctx, id, false, responses)
	if release == nil {
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, gatewayFetchLimit)
	defer cancel()
	if _, err := checkCatalogSnapshot(ctx, db, row, linked); err != nil {
		return
	}
	existing, err := catalogModelMap(row)
	if err != nil {
		return
	}
	reader := &Service{Caps: s.Caps, catalogOnly: true, responses: responses, fetch: &netFetcher{
		Catalog: true, DB: s.DB, Cancelable: true, ResolveSystemProxy: g.ResolveSystemProxy,
	}}
	list := reader.liveCatalog(ctx, row, linked)
	if len(list) == 0 || ctx.Err() != nil || slices.ContainsFunc(list, func(f fetched) bool { return strings.TrimSpace(f.id) == "" }) {
		return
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

// Keep the coder's fallback when no ACP model is enabled, without inventing a selectable row.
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
	next[0].(*jsonx.Object).Set("acpFallbackModelId", previous)
}

func (s *Service) liveCatalog(ctx context.Context, row, linked *jsonx.Object) []fetched {
	typ, _ := row.Val("type").(string)
	switch typ {
	case "azure", "copilot", "claude-subscription":
		return nil
	case "acp":
		// Background reads use linked HTTP catalogs only, never launching an agent CLI.
		cmd, _ := row.Val("acpCommand").(string)
		link, _ := row.Val("acpApiProviderId").(string)
		if link == "" || (cmd != "codex-acp" && cmd != "claude-code-acp") || linked == nil || linked.Val("enabled") != true {
			return nil
		}
		if list, ok, err := s.acpLinkedModels(ctx, cmd, linked); ok && err == nil {
			return uniqueFetched(list)
		}
		return nil
	}
	key, ok := row.Val("apiKey").(string)
	base, valid := stringOrFalsy(row.Val("baseURL"))
	if !ok || !valid || !isASCII(base) {
		return nil
	}
	if list, warning, response, err := s.fetchEachKey(ctx, row, typ, key, base); completeList(list, warning, response, err) {
		return list
	}
	return nil
}

func completeList(list []fetched, warning string, response *early, err error) bool {
	return err == nil && response == nil && warning == "" && len(list) > 0
}

func catalogProtocol(row *jsonx.Object) string {
	typ, _ := row.Val("type").(string)
	if typ == "custom" && row.Val("apiFormat") == "anthropic" {
		return "anthropic"
	}
	if typ == "cloudflare-ai-gateway" {
		base, _ := row.Val("baseURL").(string)
		if base = strings.ToLower(base); strings.Contains(base, "/anthropic") {
			return "anthropic"
		} else if strings.Contains(base, "/google") {
			return "google"
		}
	}
	return typ
}

// Only Google and Anthropic paginate; the response supplies only an opaque query cursor.
func (s *Service) catalogPages(ctx context.Context, protocol, endpoint string, headers []header, res *fetchResult) (any, bool) {
	field, param, idField := "data", "after_id", "id"
	if protocol == "google" {
		field, param, idField = "models", "pageToken", "name"
	} else if protocol != "anthropic" {
		return s.catalogJSON(res)
	}
	seen := make(map[string]bool)
	var all []any
	for page := range maxCatalogPages {
		s.catalogBytes += len(res.Body)
		if ctx.Err() != nil || s.catalogBytes > bodyLimit || !res.ok() {
			return nil, false
		}
		data, ok := res.json()
		items, _ := propOf(data, field).([]any)
		cursor, valid := pageCursor(protocol, data)
		if !ok || len(items) == 0 || !valid || seen[cursor] {
			return nil, false
		}
		if page == 0 && cursor == "" {
			return data, true
		}
		if slices.ContainsFunc(items, func(item any) bool {
			id, _ := propOf(item, idField).(string)
			if protocol == "google" {
				id = strings.TrimPrefix(id, "models/")
			}
			return jsonx.TrimJS(id) == ""
		}) {
			return nil, false
		}
		all = append(all, items...)
		if cursor == "" {
			result := jsonx.NewObject()
			result.Set(field, all)
			return result, true
		}
		u, err := url.Parse(endpoint)
		if page+1 == maxCatalogPages || len(cursor) > 8192 || err != nil {
			return nil, false
		}
		seen[cursor] = true
		q := u.Query()
		q.Set(param, cursor)
		u.RawQuery = q.Encode()
		if res, err = s.get(ctx, u.String(), headers); err != nil {
			return nil, false
		}
	}
	return nil, false
}

func pageCursor(protocol string, data any) (string, bool) {
	token, more := propOf(data, "nextPageToken"), propOf(data, "has_more")
	if protocol == "google" {
		cursor, ok := token.(string)
		return cursor, !jsonx.Truthy(more) && (token == nil || ok && (cursor == "" || jsonx.TrimJS(cursor) != ""))
	}
	if jsonx.Truthy(token) {
		return "", false
	}
	if more == nil || more == false {
		return "", true
	}
	cursor, _ := propOf(data, "last_id").(string)
	return cursor, more == true && jsonx.TrimJS(cursor) != ""
}
