package providers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/lazyre"
	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/router"
)

// thrown is an exception inside one of fetchProviderModels' try blocks.
// known: its message is one this port reproduces (a networkFetch
// rejection, the handler's own `HTTP <status>: <text>`); otherwise it is a
// V8 TypeError/SyntaxError, fine where Node falls back but deferred where
// Node shows the message.
type thrown struct {
	msg   string
	known bool
}

func (t *thrown) Error() string { return t.msg }

func typeError() error { return &thrown{} }

// early is an answer fetchProviderModels gives before writing anything.
type early struct {
	status int
	body   *jsonx.Object
}

func errorBody(msg string) *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("error", msg)
	return o
}

func failedFetch(res *fetchResult) *early {
	o := errorBody("Failed to fetch models: " + strconv.Itoa(res.Status) + " " + res.StatusText)
	o.Set("details", res.text())
	return &early{res.Status, o}
}

func httpThrown(res *fetchResult) error {
	return &thrown{"HTTP " + strconv.Itoa(res.Status) + ": " + res.StatusText, true}
}

// fetched is one entry of modelsWithCapabilities.
type fetched struct {
	id   string
	name any
	caps *jsonx.Object
	// apiFormat is the stored model's apiFormat ("" for none): a custom
	// gateway's Responses-native model (GatewayModelAPIFormat), an
	// opencode-go model's protocol.
	apiFormat string
	// description is the model's subtitle ("" for none): opencode-go.
	description string
	// probedCaps is true when ACP discovery explicitly probed this model's
	// live configOptions (empty effort/fast is authoritative; do not
	// resurrect stale values via keepACPCaps).
	probedCaps bool
}

// get is networkFetch: a *thrown for a rejection, errDefer for anything
// this port does not reproduce.
func (s *Service) get(ctx context.Context, url string, h []header) (*fetchResult, error) {
	load := func() (*fetchResult, error) { return s.fetch.Fetch(ctx, url, h) }
	if s.responses != nil {
		// Share only immutable bytes for identical URLs and credentials in this pass.
		// Each consumer decodes and commits independently. Never log the key.
		key, _ := json.Marshal([]any{url, h})
		cached, _ := s.responses.LoadOrStore(string(key), sync.OnceValues(load))
		load = cached.(func() (*fetchResult, error))
	}
	res, err := load()
	if err == nil && res.Status == http.StatusPartialContent {
		return nil, errDefer
	}
	if err != nil {
		var fe *fetchError
		if errors.As(err, &fe) {
			return nil, &thrown{fe.msg, true}
		}
		return nil, httpx.DeferBecause(fetchErrWhy(err))
	}
	return res, nil
}

// forAPI is `await getModelCapabilitiesForApi(id, typ)` for each id.
func (s *Service) forAPI(ctx context.Context, ids []string, typ string) ([]*jsonx.Object, error) {
	ops := make([]modelcaps.Op, len(ids))
	for i, id := range ids {
		ops[i] = modelcaps.Op{Fn: "forApi", ModelID: id, ProviderType: typ}
	}
	return s.caps(ctx, false, ops)
}

// withCaps pairs ids (as names too) with their forApi capabilities.
func (s *Service) withCaps(ctx context.Context, ids []string, names []any, typ string) ([]fetched, error) {
	caps, err := s.forAPI(ctx, ids, typ)
	if err != nil {
		return nil, err
	}
	out := make([]fetched, len(ids))
	for i, id := range ids {
		var name any = id
		if names != nil {
			name = names[i]
		}
		out[i] = fetched{id: id, name: name, caps: caps[i]}
	}
	return out, nil
}

// idsOfData is `data.data?.map(m => m.id) || []`. A null `data` or a
// non-array `data.data` throws a TypeError; a non-string id defers (Node
// would hand it to the capabilities lookup).
func idsOfData(data any, key string) ([]string, error) {
	if data == nil {
		return nil, typeError()
	}
	d := propOf(data, key)
	if d == nil {
		return nil, nil
	}
	arr, ok := d.([]any)
	if !ok {
		return nil, typeError()
	}
	ids := make([]string, 0, len(arr))
	for _, e := range arr {
		if e == nil {
			return nil, typeError()
		}
		id, ok := propOf(e, "id").(string)
		if !ok {
			return nil, httpx.DeferBecause("model id not a string")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// googleIDs is `(data.models || []).map(m => m.name.replace('models/', ”))`.
func googleIDs(data any) ([]string, []*jsonx.Object, error) {
	if data == nil {
		return nil, nil, typeError()
	}
	list, ok := listOrEmpty(propOf(data, "models"))
	if !ok {
		return nil, nil, typeError()
	}
	ids := make([]string, 0, len(list))
	objs := make([]*jsonx.Object, 0, len(list))
	for _, e := range list {
		m, ok := jsonx.AsObject(e)
		if !ok {
			return nil, nil, typeError() // null.name / undefined.replace
		}
		name, ok := m.Val("name").(string)
		if !ok {
			return nil, nil, typeError()
		}
		ids = append(ids, strings.Replace(name, "models/", "", 1))
		objs = append(objs, m)
	}
	return ids, objs, nil
}

// A partial list can serve a preview but cannot replace a stored catalog.
func itemsWithID(data any, requireComplete bool) ([]*jsonx.Object, error) {
	if data == nil {
		return nil, typeError()
	}
	arr, _ := propOf(data, "data").([]any)
	var out []*jsonx.Object
	for _, e := range arr {
		if m, ok := jsonx.AsObject(e); ok {
			if id, _ := m.Val("id").(string); jsonx.TrimJS(id) != "" {
				out = append(out, m)
			}
		}
	}
	if requireComplete && len(out) != len(arr) {
		return nil, errDefer
	}
	return out, nil
}

// A manual response can show the valid subset, but only a complete catalog may replace stored rows.
func (s *Service) gatewayItems(data any) ([]*jsonx.Object, error) {
	items, err := itemsWithID(data, s.catalogOnly)
	if !s.catalogOnly {
		raw, _ := propOf(data, "data").([]any)
		if len(items) != len(raw) {
			s.preview = true
		}
	}
	return items, err
}

// Check pagination before provider-specific parsers discard the response envelope.
// No caller may persist a single page as a replacement catalog.
func (s *Service) catalogJSON(res *fetchResult) (any, bool) {
	data, ok := res.json()
	if jsonx.Truthy(propOf(data, "has_more")) || jsonx.Truthy(propOf(data, "nextPageToken")) {
		return nil, false
	}
	return data, ok
}

// Gateway declarations outrank stored hints, which outrank local guesses.
func gatewayCatalogBase(inferred, saved *jsonx.Object) *jsonx.Object {
	old, ok := jsonx.AsObject(propOf(saved, "capabilities"))
	if !ok {
		return inferred
	}
	base := inferred.Clone()
	if image, ok := old.Val("imageOutput").(bool); ok {
		base.Set("imageOutput", image)
	}
	for _, key := range []string{"serviceTiers", "reasoningLevels", "reasoning", "contextWindow", "maxOutputTokens"} {
		if v := old.Val(key); jsonx.Truthy(v) {
			base.Set(key, v)
		}
	}
	return base
}

func (s *Service) gatewayModels(ctx context.Context, row *jsonx.Object, items []*jsonx.Object, typ string, magpie bool) ([]fetched, error) {
	ids := make([]string, len(items))
	names := make([]any, len(items))
	for i, m := range items {
		ids[i] = m.Val("id").(string)
		names[i] = gatewayModelName(m, ids[i])
	}
	list, err := s.withCaps(ctx, ids, names, typ)
	if err != nil {
		return nil, err
	}
	var saved map[string]*jsonx.Object
	if jsonx.Truthy(row.Val("baseURL")) {
		saved, err = catalogModelMap(row)
		if err != nil {
			return nil, err
		}
	}
	for i := range list {
		base := gatewayCatalogBase(list[i].caps, saved[list[i].id])
		list[i].caps = applyGatewayModelHints(base, items[i], magpie)
		if typ == "custom" {
			list[i].apiFormat = GatewayModelAPIFormat(items[i], magpie)
		}
	}
	return list, nil
}

// standard runs the try/catch most cases share: on success parse(data);
// a non-ok status answers it (custom base URL) or throws `HTTP <s>: <t>`;
// the catch answers "Failed to connect to provider" (custom base URL) or
// falls back.
func (s *Service) standard(ctx context.Context, custom bool, protocol, url string, h []header, parse func(data any) ([]fetched, error), fallback func() ([]fetched, error)) ([]fetched, *early, error) {
	res, err := s.get(ctx, url, h)
	if err == nil {
		if res.ok() {
			data, ok := s.catalogPages(ctx, protocol, url, h, res)
			if !ok {
				err = typeError()
			} else {
				var list []fetched
				if list, err = parse(data); err == nil {
					return list, nil, nil
				}
			}
		} else {
			if custom {
				return nil, failedFetch(res), nil
			}
			err = httpThrown(res)
		}
	}
	var t *thrown
	if !errors.As(err, &t) {
		return nil, nil, fetchDefer(err, "fetch rejected")
	}
	if custom {
		if !t.known {
			return nil, nil, httpx.DeferBecause("custom fetch error")
		}
		return nil, &early{500, errorBody("Failed to connect to provider: " + t.msg)}, nil
	}
	if s.catalogOnly || fallback == nil {
		return nil, nil, nil
	}
	s.preview = true
	list, err := fallback()
	return list, nil, err
}

const zaiCodingBase = "https://api.z.ai/api/coding/paas/v4"

func bearer(key string) []header {
	return []header{{"Authorization", "Bearer " + key}, {"Content-Type", "application/json"}}
}

func anthropicHeaders(key string) []header {
	return []header{{"x-api-key", key}, {"anthropic-version", "2023-06-01"}, {"Content-Type", "application/json"}}
}

var (
	trailingSlashes = lazyre.New(`/+$`)
	versionSuffix   = lazyre.New(`(?i)/v\d+[a-z]*$`)
)

// deferredFetchTypes need Node: OAuth tokens (copilot,
// claude-subscription), ACP agent processes.
var deferredFetchTypes = map[string]bool{"copilot": true, "claude-subscription": true, "acp": true}

// FetchModels is POST /api/providers/:id/models/fetch.
func (s *Service) FetchModels(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	id := router.Param(r, "id")
	if isPluginProvider(id) {
		return httpx.DeferBecause("plugin provider") // the plugin runtime fetches
	}
	db, err := s.db()
	if err != nil {
		return err
	}
	if s.Bridge == nil {
		return httpx.DeferBecause("no bridge")
	}
	ctx := r.Context()
	release := s.claimFetch(ctx, id, true, nil)
	if release == nil {
		return ctx.Err()
	}
	defer release()
	row, err := providerByID(ctx, db, id)
	if err != nil {
		return httpx.DeferBecause("provider row")
	}
	if row == nil {
		httpx.Error(w, r, 404, "Provider not found")
		return nil
	}
	typ, _ := row.Val("type").(string)
	if deferredFetchTypes[typ] && !(typ == "acp" && s.acpFetchInGo()) {
		return httpx.DeferBecause("provider type " + typ)
	}
	// Inputs the merge after the switch throws on, and values the URL and
	// headers are built from that this port only handles as strings: leave
	// them to Node before calling the provider.
	existing, err := catalogModelMap(row)
	if err != nil {
		return err
	}
	var list []fetched
	var warning string
	var linked *jsonx.Object
	reader := &Service{Caps: s.Caps, fetch: s.fetch}
	if typ == "acp" {
		if link, _ := row.Val("acpApiProviderId").(string); link != "" {
			linked, err = providerByID(ctx, db, link)
			if err != nil {
				return httpx.DeferBecause("provider row")
			}
		}
		var er *early
		reader.ACPDiscover, reader.CodexCatalogFile = s.ACPDiscover, s.CodexCatalogFile
		if list, er, err = reader.fetchACP(ctx, db, row, linked); err != nil {
			return err
		}
		if er != nil {
			httpx.JSON(w, r, er.status, er.body)
			return nil
		}
	} else {
		apiKey, ok := row.Val("apiKey").(string)
		if !ok {
			return httpx.DeferBecause("apiKey not a string")
		}
		baseURL, ok := stringOrFalsy(row.Val("baseURL"))
		if !ok || !isASCII(baseURL) {
			return httpx.DeferBecause("baseURL")
		}
		if ch := row.Val("customHeaders"); ch != nil {
			if _, ok := ch.(string); !ok {
				return httpx.DeferBecause("customHeaders not a string")
			}
		}
		var er *early
		list, warning, er, err = reader.fetchEachKey(ctx, row, typ, apiKey, baseURL)
		if err != nil {
			return err
		}
		if er != nil {
			httpx.JSON(w, r, er.status, er.body)
			return nil
		}
	}

	if (typ == "openrouter" || typ == "acp") && reader.preview && len(list) > 0 && warning == "" {
		warning = "Partial model catalog"
	}
	if typ == "openrouter" && reader.preview && len(list) == 0 {
		list, err = reader.withCaps(ctx, openRouterFallback, nil, typ)
		if err != nil {
			return err
		}
	}
	// A preview can still answer the caller, but cannot replace a complete list.
	persist := !reader.preview && warning == "" && len(list) > 0
	for _, f := range list {
		if strings.TrimSpace(f.id) == "" {
			persist = false
		}
	}
	// Merge with the stored list, keeping the user's per-model settings.
	autoByID := map[string]*jsonx.Object{}
	for _, f := range list {
		autoByID[f.id] = f.caps
	}
	all := mergeCatalog(row, existing, list)
	toStore, err := asObjects(all)
	if err != nil {
		return err
	}

	// The answer's capabilities, computed before the write so a bridge
	// failure still defers cleanly.
	autos := make([]*jsonx.Object, len(toStore))
	var ops []modelcaps.Op
	var at []int
	for i, m := range toStore {
		mid := m.Val("id").(string)
		if c, ok := autoByID[mid]; ok {
			autos[i] = c
			continue
		}
		ops = append(ops, modelcaps.Op{Fn: "forApi", ModelID: mid, ProviderType: capTypeFor(typ, m.Val("apiFormat"))})
		at = append(at, i)
	}
	res, err := s.caps(ctx, false, ops)
	if err != nil {
		return err
	}
	for k, i := range at {
		autos[i] = res[k]
	}
	ops = make([]modelcaps.Op, len(toStore))
	for i, m := range toStore {
		ops[i] = modelcaps.Op{Fn: "withOverrides", ModelID: m.Val("id").(string), ProviderType: capTypeFor(typ, m.Val("apiFormat")), Options: forProvider(overrideOptions(m, autos[i], true), row)}
	}
	merged, err := s.caps(ctx, false, ops)
	if err != nil {
		return err
	}

	if persist {
		valid := validModels(all)
		cur, err := s.storeAvailable(ctx, db, row, valid, linked)
		if errors.Is(err, errCatalogChanged) {
			httpx.Error(w, r, 409, "Provider changed during fetch. Fetch models again.")
			return nil
		}
		if err != nil {
			return err
		}
		s.mu.Lock()
		delete(s.queued, id)
		s.mu.Unlock()
		if cur != nil {
			s.broadcast("provider_updated", cur)
		}
	}

	ids := make([]any, len(toStore))
	models := make([]any, len(toStore))
	for i, m := range toStore {
		ids[i] = m.Val("id")
		o := jsonx.NewObject()
		o.Set("id", m.Val("id"))
		copyIfPresent(o, m, "name")
		copyIfPresent(o, m, "description")
		o.Set("capabilities", merged[i])
		o.Set("autoDetectedCapabilities", autos[i])
		copyIfPresent(o, m, "isManual")
		copyIfPresent(o, m, "apiFormat")
		models[i] = o
	}
	out := jsonx.NewObject()
	if !persist {
		out.Set("preview", true)
	}
	if warning != "" {
		out.Set("warning", warning)
	}
	out.Set("data", ids)
	out.Set("models", models)
	httpx.JSON(w, r, 200, out)
	return nil
}

// Both callers store the same ACP capabilities and per-model settings.
func normalizeModel(typ string, f fetched, ex *jsonx.Object) *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("id", f.id)
	o.Set("name", f.name)
	if f.description != "" {
		o.Set("description", f.description)
	}
	if typ == "acp" && !f.probedCaps {
		o.Set("capabilities", keepACPCaps(f.caps, ex))
	} else {
		o.Set("capabilities", f.caps)
	}
	if f.apiFormat != "" {
		o.Set("apiFormat", f.apiFormat)
	}
	for _, k := range []string{"capabilityOverrides", "providerOptions", "customHeaders", "extraBody", "imageGenerationMode"} {
		copyIfPresent(o, ex, k)
	}
	return o
}

// Desktop displays the first row for an ID. Keep its choices and fill in
// settings that were saved on later rows, without changing the PUT path.
func catalogModelMap(row *jsonx.Object) (map[string]*jsonx.Object, error) {
	typ, _ := row.Val("type").(string)
	return indexStoredModels(row.Val("availableModels"), func(first, later *jsonx.Object) *jsonx.Object {
		merged := first.Clone()
		for _, key := range []string{"capabilities", "capabilityOverrides", "providerOptions"} {
			if extra, ok := jsonx.AsObject(later.Val(key)); ok {
				prior, _ := jsonx.AsObject(first.Val(key))
				merged.Set(key, mergeStoredSettings(key, prior, extra))
			}
		}
		for _, key := range []string{"customHeaders", "extraBody", "imageGenerationMode"} {
			if !first.Has(key) {
				copyIfPresent(merged, later, key)
			}
		}
		if !keepModelFormat(typ, first) && keepModelFormat(typ, later) {
			copyIfPresent(merged, later, "apiFormat")
			merged.Delete("apiFormatDetected")
		}
		if first.Val("isManual") != true && later.Val("isManual") == true {
			merged.Set("isManual", true)
			copyIfPresent(merged, later, "name")
		}
		return merged
	})
}

func mergeStoredSettings(key string, first, later *jsonx.Object) *jsonx.Object {
	settings := jsonx.Assign(later, first)
	if key == "capabilityOverrides" && first != nil {
		prior, _ := jsonx.AsObject(first.Val("pricing"))
		extra, _ := jsonx.AsObject(later.Val("pricing"))
		if prior != nil && extra != nil {
			settings.Set("pricing", jsonx.Assign(extra, prior))
		}
	}
	return settings
}

// A short list cannot erase a configured model, even on a manual refresh.
func mergeCatalog(row *jsonx.Object, existing map[string]*jsonx.Object, list []fetched) []any {
	typ, _ := row.Val("type").(string)
	next := make([]any, 0, len(list))
	for _, f := range list {
		ex := existing[f.id]
		o := normalizeModel(typ, f, ex)
		if ex != nil && ex.Val("isManual") == true {
			o.Set("isManual", true)
			if name, _ := ex.Val("name").(string); strings.TrimSpace(name) != "" {
				o.Set("name", name)
			}
		}
		if keepModelFormat(typ, ex) {
			copyIfPresent(o, ex, "apiFormat")
		} else if f.apiFormat != "" && o.Val("isManual") == true {
			o.Set("apiFormatDetected", true)
		}
		next = append(next, o)
		delete(existing, f.id)
	}
	stored, _ := row.Val("availableModels").([]any)
	for _, e := range stored {
		id, _ := propOf(e, "id").(string)
		saved := existing[id]
		if id != "" && saved != nil && (saved.Val("isManual") == true || hasOwnSettings(saved) || keepModelFormat(typ, saved)) {
			// A retained manual row need not remain the head of the ACP catalog.
			if saved.Has("acpFallbackModelId") {
				saved = saved.Clone()
				saved.Delete("acpFallbackModelId")
			}
			next = append(next, saved)
			delete(existing, id)
		}
	}
	return next
}

// Responses on a custom gateway and OpenCode Go protocols are detected,
// not overrides. A manually added model keeps its explicit protocol.
func keepModelFormat(typ string, model *jsonx.Object) bool {
	if model == nil || model.Val("apiFormatDetected") == true || !jsonx.Truthy(model.Val("apiFormat")) {
		return false
	}
	return model.Val("isManual") == true || (typ != "opencode-go" && !(typ == "custom" && model.Val("apiFormat") == "openai-responses"))
}

// fetchEachKey is fetchList for a key field holding several keys
// (multi-key-fetch.ts): each key lists the models it reaches, and the lists
// are merged in key order. Paginated catalogs require every key. Other manual
// lists may preview successful keys or report the first error if all failed.
func (s *Service) fetchEachKey(ctx context.Context, row *jsonx.Object, typ, apiKey, baseURL string) ([]fetched, string, *early, error) {
	keys := SplitAPIKeys(apiKey)
	if len(keys) < 2 {
		list, warning, er, err := s.fetchList(ctx, row, typ, apiKey, baseURL)
		return uniqueFetched(list), warning, er, err
	}
	var merged []fetched
	seen := map[string]bool{}
	var warning string
	var firstEr *early
	var firstErr error
	ok := false
	protocol := catalogProtocol(row)
	for i, k := range keys {
		list, warn, er, err := s.fetchList(ctx, row, typ, k, baseURL)
		if (protocol == "google" || protocol == "anthropic") && (s.preview || !completeList(list, warn, er, err)) {
			// A missing page from one key makes the entire union incomplete.
			return nil, "", &early{502, errorBody("Incomplete model catalog")}, nil
		}
		if !completeList(list, warn, er, err) {
			if s.catalogOnly {
				return nil, warn, er, err
			}
			s.preview = true
		}
		if err != nil || er != nil {
			if i == 0 {
				firstEr, firstErr = er, err
			}
			continue
		}
		ok = true
		if warning == "" {
			warning = warn
		}
		for _, f := range list {
			if !seen[f.id] {
				seen[f.id] = true
				merged = append(merged, f)
			}
		}
	}
	if !ok {
		return nil, "", firstEr, firstErr
	}
	return merged, warning, nil, nil
}

// uniqueFetched keeps the first model of each id. Magpie asked with
// X-Magpie-Drawers lists a model that both chats and draws (Nano Banana)
// twice under one id, once as a chat model and once as kind "image": stored
// twice, it showed as two rows of one name, and only one of them toggled
// (X: @iamforu_).
func uniqueFetched(list []fetched) []fetched {
	seen := make(map[string]bool, len(list))
	out := list[:0:0]
	for _, f := range list {
		if !seen[f.id] {
			seen[f.id] = true
			out = append(out, f)
		}
	}
	return out
}

func (s *Service) fetchList(ctx context.Context, row *jsonx.Object, typ, apiKey, baseURL string) ([]fetched, string, *early, error) {
	custom := baseURL != ""
	or := func(def string) string {
		if baseURL != "" {
			return baseURL
		}
		return def
	}
	static := func(ids []string, names []any, capType string) func() ([]fetched, error) {
		return func() ([]fetched, error) { return s.withCaps(ctx, ids, names, capType) }
	}
	switch typ {
	case "openai":
		urls, h, err := gatewayCatalogRequest(row, apiKey, or("https://api.openai.com/v1"))
		if err != nil {
			return nil, "", nil, err
		}
		u := urls[0]
		list, er, err := s.standard(ctx, custom, typ, u, h,
			func(data any) ([]fetched, error) {
				items, err := s.gatewayItems(data)
				if err != nil {
					return nil, err
				}
				magpie := IsMagpieProvider(row.Val("id"), apiKey, baseURL)
				list, err := s.gatewayModels(ctx, row, items, "openai", magpie)
				if err != nil {
					return nil, err
				}
				return s.withEmbedders(ctx, row, list, items, u, h, "openai", magpie)
			},
			static([]string{"gpt-4o-mini", "gpt-4o", "gpt-4-turbo", "gpt-3.5-turbo"}, nil, "openai"))
		return list, "", er, err

	case "anthropic":
		list, er, err := s.standard(ctx, custom, typ, or("https://api.anthropic.com/v1")+"/models", anthropicHeaders(apiKey),
			func(data any) ([]fetched, error) {
				ids, err := idsOfData(data, "data")
				if err != nil {
					return nil, err
				}
				return s.withCaps(ctx, ids, nil, "anthropic")
			},
			static([]string{
				"claude-opus-4-1-20250805", "claude-opus-4-20250514", "claude-sonnet-4-20250514", "claude-3-7-sonnet-20250219",
				"claude-3-5-haiku-20241022", "claude-3-haiku-20240307", "claude-opus-4-1", "claude-opus-4-0", "claude-sonnet-4-0",
				"claude-3-7-sonnet-latest", "claude-3-5-haiku-latest",
			}, nil, "anthropic"))
		return list, "", er, err

	case "google":
		base := trailingSlashes.ReplaceAllString(or("https://generativelanguage.googleapis.com/v1beta"), "")
		list, er, err := s.standard(ctx, custom, typ, base+"/models?key="+url.QueryEscape(apiKey), []header{{"x-goog-api-key", apiKey}},
			func(data any) ([]fetched, error) {
				ids, objs, err := googleIDs(data)
				if err != nil {
					return nil, err
				}
				// Every throw a model can cause comes before the lookup.
				names := make([]any, len(ids))
				streaming := make([]bool, len(ids))
				for i, m := range objs {
					names[i] = ids[i]
					if d := m.Val("displayName"); jsonx.Truthy(d) {
						names[i] = d
					}
					switch g := m.Val("supportedGenerationMethods").(type) {
					case nil:
					case []any:
						for _, x := range g {
							if x == "generateContent" {
								streaming[i] = true
							}
						}
					case string:
						streaming[i] = strings.Contains(g, "generateContent")
					default:
						if jsonx.Truthy(g) {
							return nil, typeError() // .includes is not a function
						}
					}
				}
				list, err := s.withCaps(ctx, ids, names, "google")
				if err != nil {
					return nil, err
				}
				for i := range list {
					if streaming[i] {
						c := list[i].caps.Clone()
						c.Set("streaming", true)
						list[i].caps = c
					}
				}
				return list, nil
			},
			static([]string{"gemini-2.5-flash", "gemini-2.0-flash", "gemini-1.5-pro", "gemini-1.5-flash", "gemini-1.0-pro"}, nil, "google"))
		return list, "", er, err

	case "aihubmix": // G356
		list, er, err := s.fetchAihubmix(ctx, apiKey, baseURL)
		return list, "", er, err

	case "opencode-go": // G355
		return s.fetchOpenCodeGo(ctx, row, apiKey, baseURL)

	case "openrouter": // G353
		list, err := s.fetchOpenRouter(ctx, row, apiKey, baseURL)
		return list, "", nil, err

	case "deepseek", "zai-coding-plan":
		def, capType := "https://api.deepseek.com", "deepseek"
		fb := static([]string{"deepseek-flash", "deepseek-v4-pro"}, nil, "deepseek")
		if typ == "zai-coding-plan" {
			def, capType = zaiCodingBase, "zhipuai"
			baseURL = strings.TrimRight(strings.TrimSpace(or(def)), "/")
			if baseURL == "" {
				return nil, "", nil, errDefer
			}
			fb = static([]string{"glm-4.7", "glm-4.6", "glm-4.5"}, []any{"GLM 4.7", "GLM 4.6", "GLM 4.5"}, "zhipuai")
		}
		list, er, err := s.standard(ctx, false, typ, or(def)+"/models", bearer(apiKey),
			func(data any) ([]fetched, error) {
				ids, err := idsOfData(data, "data")
				if err != nil {
					return nil, err
				}
				return s.withCaps(ctx, ids, nil, capType)
			}, fb)
		return list, "", er, err

	case "moonshot", "volcengine":
		def := "https://api.moonshot.cn/v1"
		if typ == "volcengine" {
			def = "https://ark.cn-beijing.volces.com/api/v3"
		}
		res, err := s.get(ctx, or(def)+"/models", bearer(apiKey))
		if err != nil {
			// No try here: the handler's outer catch answers.
			var t *thrown
			if errors.As(err, &t) && t.known {
				return nil, "", &early{500, errorBody("Failed to fetch provider models: " + t.msg)}, nil
			}
			return nil, "", nil, fetchDefer(err, "fetch rejected")
		}
		if !res.ok() {
			return nil, "", failedFetch(res), nil
		}
		data, ok := s.catalogJSON(res)
		if !ok {
			return nil, "", nil, httpx.DeferBecause("response not JSON")
		}
		ids, err := idsOfData(data, "data")
		if err != nil {
			return nil, "", nil, fetchDefer(err, "model list shape")
		}
		list, err := s.withCaps(ctx, ids, nil, typ)
		if err != nil {
			return nil, "", nil, err
		}
		if typ == "volcengine" {
			for i := range list {
				if !isASCII(list[i].id) {
					return nil, "", nil, httpx.DeferBecause("non-ASCII model id") // toLowerCase's Unicode rules
				}
				// Node sets imageOutput on the object the lookup returned;
				// a copy keeps any cached capabilities intact.
				if strings.Contains(strings.ToLower(list[i].id), "seedream") {
					c := list[i].caps.Clone()
					c.Set("imageOutput", true)
					list[i].caps = c
				}
			}
		}
		return list, "", nil, nil

	case "kimi-coding-plan":
		fb := func() ([]fetched, error) {
			return []fetched{{id: "kimi-for-coding", name: "kimi-for-coding", caps: kimiCaps(jsonx.NewObject())}}, nil
		}
		list, er, err := s.standard(ctx, false, typ, or("https://api.kimi.com/coding/v1")+"/models", bearer(apiKey),
			func(data any) ([]fetched, error) {
				if data == nil {
					return nil, typeError()
				}
				items, ok := listOrEmpty(propOf(data, "data"))
				if !ok {
					return nil, typeError()
				}
				out := make([]fetched, 0, len(items))
				for _, e := range items {
					if e == nil {
						return nil, typeError()
					}
					m, ok := jsonx.AsObject(e)
					if !ok {
						return nil, httpx.DeferBecause("model entry shape")
					}
					mid, ok := m.Val("id").(string)
					if !ok {
						return nil, httpx.DeferBecause("model entry shape")
					}
					var name any = mid
					if d := m.Val("display_name"); jsonx.Truthy(d) {
						name = d
					}
					out = append(out, fetched{id: mid, name: name, caps: kimiCaps(m)})
				}
				return out, nil
			}, fb)
		return list, "", er, err

	case "azure":
		list, err := s.withCaps(ctx,
			[]string{"model-router", "gpt-4o-mini", "gpt-4o", "gpt-4", "gpt-4-turbo", "gpt-35-turbo", "o1-preview", "o1-mini"},
			[]any{"Model Router", "GPT-4o Mini", "GPT-4o", "GPT-4", "GPT-4 Turbo", "GPT-3.5 Turbo", "o1 Preview", "o1 Mini"}, "azure")
		return list, "", nil, err

	case "custom":
		return s.fetchCustom(ctx, row, apiKey, baseURL)

	case "ollama":
		base := or("http://localhost:11434/v1")
		res, err := s.get(ctx, base+"/models", []header{{"Content-Type", "application/json"}})
		if err == nil {
			if !res.ok() {
				return nil, "", failedFetch(res), nil
			}
			data, ok := s.catalogJSON(res)
			if !ok {
				return nil, "", nil, httpx.DeferBecause("response not JSON")
			}
			ids, err := idsOfData(data, "data")
			if err != nil {
				return nil, "", nil, fetchDefer(err, "model list shape")
			}
			list, err := s.withCaps(ctx, ids, nil, "ollama")
			return list, "", nil, err
		}
		var t *thrown
		if errors.As(err, &t) && t.known {
			return nil, "", &early{500, errorBody("Failed to connect to Ollama. Make sure Ollama is running at " + base + ": " + t.msg)}, nil
		}
		return nil, "", nil, fetchDefer(err, "fetch rejected")

	case "cloudflare-ai-gateway":
		if baseURL == "" {
			return nil, "", &early{400, errorBody("Gateway URL is required (e.g., https://gateway.ai.cloudflare.com/v1/{account_id}/{gateway_id}/openai)")}, nil
		}
		var endpoint, capType string
		var h []header
		var fb func() ([]fetched, error)
		parse := func(data any) ([]fetched, error) {
			ids, err := idsOfData(data, "data")
			if err != nil {
				return nil, err
			}
			return s.withCaps(ctx, ids, nil, capType)
		}
		switch catalogProtocol(row) {
		case "anthropic":
			endpoint, capType = baseURL+"/models", "anthropic"
			h = []header{{"x-api-key", apiKey}, {"anthropic-version", "2023-06-01"}}
			fb = static([]string{"claude-sonnet-4-20250514", "claude-opus-4-20250918", "claude-3-5-haiku-20241022"}, nil, "anthropic")
		case "google":
			endpoint, capType = baseURL+"/models?key="+url.QueryEscape(apiKey), "google"
			fb = func() ([]fetched, error) { return nil, nil }
			parse = func(data any) ([]fetched, error) {
				ids, _, err := googleIDs(data)
				if err != nil {
					return nil, err
				}
				return s.withCaps(ctx, ids, nil, "google")
			}
		default:
			endpoint, capType = baseURL+"/models", "openai"
			h = bearer(apiKey)
			fb = static([]string{"gpt-4o", "gpt-4o-mini", "gpt-4-turbo"}, nil, "openai")
		}
		// A non-ok status leaves the list empty (no throw); every throw
		// in the try falls back.
		res, err := s.get(ctx, endpoint, h)
		if err == nil {
			if !res.ok() {
				return nil, "", nil, nil
			}
			data, ok := s.catalogPages(ctx, capType, endpoint, h, res)
			if !ok {
				err = typeError()
			} else {
				var list []fetched
				if list, err = parse(data); err == nil {
					return list, "", nil, nil
				}
			}
		}
		var t *thrown
		if !errors.As(err, &t) {
			return nil, "", nil, fetchDefer(err, "fetch rejected")
		}
		if s.catalogOnly {
			return nil, "", nil, err
		}
		s.preview = true
		list, err := fb()
		return list, "", nil, err
	}
	return nil, "", &early{400, errorBody("Unsupported provider type")}, nil
}

// kimiCaps is the Kimi case's buildCapabilities.
func kimiCaps(m *jsonx.Object) *jsonx.Object {
	or := func(k string) any {
		if v := m.Val(k); v != nil {
			return v
		}
		return false
	}
	vision := or("supports_image_in")
	if !jsonx.Truthy(vision) {
		vision = or("supports_video_in")
	}
	c := jsonx.NewObject()
	c.Set("streaming", true)
	c.Set("functionCalling", true)
	c.Set("vision", vision)
	c.Set("reasoning", or("supports_reasoning"))
	if v, has := m.Get("context_length"); has {
		c.Set("contextWindow", v)
	}
	return c
}

// Direct and linked catalogs must use the same tenant path and credential headers.
func gatewayCatalogRequest(row *jsonx.Object, apiKey, baseURL string) ([]string, []header, error) {
	if _, ok := parseFetchURL(jsonx.TrimJS(baseURL)); !ok {
		return nil, nil, errDefer
	}
	var customHeaders any
	if raw, _ := row.Val("customHeaders").(string); raw != "" {
		v, err := jsonx.Parse([]byte(raw))
		if err != nil {
			return nil, nil, errDefer
		}
		customHeaders = v
	}

	typ, _ := row.Val("type").(string)
	anthropic := typ == "custom" && row.Val("apiFormat") == "anthropic"

	// {...authHeaders, 'Content-Type': ..., ...customHeadersObj}
	hdr := jsonx.NewObject()
	if anthropic {
		hdr.Set("x-api-key", apiKey)
		hdr.Set("anthropic-version", "2023-06-01")
	} else {
		hdr.Set("Authorization", "Bearer "+apiKey)
	}
	hdr.Set("Content-Type", "application/json")
	for _, g := range gatewayListHeaders(row, apiKey, baseURL) {
		hdr.Set(g.Name, g.Value)
	}
	switch ch := customHeaders.(type) {
	case nil, float64, bool:
	case *jsonx.Object:
		for _, k := range ch.Keys() {
			v, ok := ch.Val(k).(string)
			if !ok {
				return nil, nil, httpx.DeferBecause("custom header value not a string") // undici's String() of the value
			}
			hdr.Set(k, v)
		}
	default:
		return nil, nil, httpx.DeferBecause("custom headers not an object") // a string or an array spreads its indexes
	}
	h := make([]header, 0, hdr.Len())
	for _, k := range hdr.Keys() {
		h = append(h, header{k, hdr.Val(k).(string)})
	}

	urls := gatewayModelsURLs(typ, baseURL)
	if len(urls) == 0 {
		return nil, nil, errDefer
	}
	return urls, h, nil
}

// fetchCustom is the 'custom' case: /models (and /v1/models) with the
// provider's headers; any failure falls back to the stored list with a
// warning.
func (s *Service) fetchCustom(ctx context.Context, row *jsonx.Object, apiKey, baseURL string) ([]fetched, string, *early, error) {
	if baseURL == "" {
		return nil, "", &early{400, errorBody("Base URL is required for custom providers")}, nil
	}
	urls, h, err := gatewayCatalogRequest(row, apiKey, baseURL)
	if err != nil {
		return nil, "", nil, err
	}
	capType := catalogProtocol(row)

	var res *fetchResult
	var from string
	for _, from = range urls {
		if res, err = s.get(ctx, from, h); err != nil || res.ok() {
			break
		}
	}
	if err == nil {
		if res.ok() {
			data, ok := s.catalogPages(ctx, capType, from, h, res)
			if !ok {
				return nil, "", nil, httpx.DeferBecause("response not JSON") // the SyntaxError's text is in the warning
			}
			items, err := s.gatewayItems(data)
			if err != nil {
				return nil, "", nil, fetchDefer(err, "model list shape")
			}
			magpie := IsMagpieProvider(row.Val("id"), apiKey, baseURL)
			list, err := s.gatewayModels(ctx, row, items, capType, magpie)
			if err == nil {
				list, err = s.withEmbedders(ctx, row, list, items, from, h, capType, magpie)
			}
			return list, "", nil, err
		}
		err = httpThrown(res)
	}
	var t *thrown
	if !errors.As(err, &t) || !t.known {
		return nil, "", nil, fetchDefer(err, "fetch rejected")
	}
	warning := "Could not list models from the provider (" + t.msg + "). Showing previously stored models — add model names manually if the list is incomplete."
	stored, _ := row.Val("availableModels").([]any)
	var ids []string
	var names []any
	saved, err := catalogModelMap(row)
	if err != nil {
		return nil, warning, nil, err
	}
	for _, e := range stored {
		mid, _ := propOf(e, "id").(string)
		if mid == "" {
			continue
		}
		m := saved[mid]
		ids = append(ids, mid)
		var name any = mid
		if n := m.Val("name"); jsonx.Truthy(n) {
			name = n
		}
		names = append(names, name)
	}
	if len(ids) == 0 {
		return nil, warning, nil, nil
	}
	list, err := s.withCaps(ctx, ids, names, "custom")
	for i := range list {
		model := saved[list[i].id]
		list[i].caps = gatewayCatalogBase(list[i].caps, model)
		if storedEmbeds(model) { // only the gateway could say so
			list[i].caps = list[i].caps.Clone()
			list[i].caps.Set("embedding", true)
		}
	}
	return list, warning, nil, err
}

// Check before sending a queued request and again inside the write transaction.
func checkCatalogSnapshot(ctx context.Context, q querier, expected, linked *jsonx.Object) (*jsonx.Object, error) {
	id, _ := expected.Val("id").(string)
	cur, err := providerByID(ctx, q, id)
	if err != nil {
		return nil, httpx.DeferBecause("store")
	}
	if cur == nil {
		return nil, errCatalogChanged
	}
	// Model PUTs do not bump updatedAt. Compare the whole snapshot inside
	// the SQLite transaction, including edits made by the other process.
	if jsonx.MarshalString(cur) != jsonx.MarshalString(expected) {
		return nil, errCatalogChanged
	}
	if linked != nil {
		linkedID, _ := linked.Val("id").(string)
		current, err := providerByID(ctx, q, linkedID)
		if err != nil || current == nil || linkedRevision(current) != linkedRevision(linked) {
			return nil, errCatalogChanged
		}
	}
	return cur, nil
}

// storeAvailable returns a row only after commit. A replay is silent; deletion is a conflict.
func (s *Service) storeAvailable(ctx context.Context, db *sql.DB, expected *jsonx.Object, valid []any, linked *jsonx.Object) (*jsonx.Object, error) {
	id, _ := expected.Val("id").(string)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, httpx.DeferBecause("store")
	}
	defer tx.Rollback()
	cur, err := checkCatalogSnapshot(ctx, tx, expected, linked)
	if err != nil {
		return nil, err
	}
	// Check after CAS: even a replay must report a conflicting edit, but needs no write or broadcast.
	if jsonx.Equal(jsonx.Marshal(valid), jsonx.Marshal(cur.Val("availableModels"))) {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `update "providers" set "available_models" = ? where "providers"."id" = ?`, jsonx.MarshalString(valid), id); err != nil {
		return nil, httpx.DeferBecause("store")
	}
	if err := tx.Commit(); err != nil {
		return nil, httpx.DeferBecause("store")
	}
	cur.Set("availableModels", valid)
	return cur, nil
}
