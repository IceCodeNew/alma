package providers

import (
	"cmp"
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"sync"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// G353: the 'openrouter' case of fetchProviderModels, with
// fetchOpenRouterModelCatalog and getOpenRouterApiCapabilities
// (electron/openrouter-images.ts). Two catalogs, /models and
// /images/models, fetched side by side; one answering is enough, merged by
// id in first-seen order. Both failing falls back to four fixed ids.
// Inputs Node treats in ways no real catalog sends (a non-string truthy id,
// modalities that are not an array) are left to Node.

var openRouterFallback = []string{"openai/gpt-4o-mini", "openai/gpt-4o", "anthropic/claude-3.5-sonnet", "google/gemini-pro-1.5"}

// orModel is one merged catalog entry: what the fetch reads of it.
type orModel struct {
	id       string
	name     any // the last truthy name
	ctx      any // the last non-null context_length
	imageIn  bool
	imageOut bool
}

func jsTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

// hasImage is `m?.includes('image')` over an array (or the union of a
// merge); ok=false for a value that is not an array or nullish.
func hasImage(v any) (bool, bool) {
	if v == nil {
		return false, true
	}
	arr, ok := v.([]any)
	if !ok {
		return false, false
	}
	for _, e := range arr {
		if e == "image" {
			return true, true
		}
	}
	return false, true
}

// mergeOpenRouter is mergeOpenRouterModelCatalogs.
func mergeOpenRouter(catalogs [][]any) ([]*orModel, error) {
	var out []*orModel
	byID := map[string]*orModel{}
	for _, cat := range catalogs {
		for _, e := range cat {
			m, ok := jsonx.AsObject(e)
			if !ok {
				continue // null?.id, (5).id: undefined
			}
			idv := m.Val("id")
			if !jsTruthy(idv) {
				continue
			}
			id, ok := idv.(string)
			if !ok {
				return nil, errDefer
			}
			var in, outImg bool
			if arch, ok := jsonx.AsObject(m.Val("architecture")); ok {
				var ok1, ok2 bool
				in, ok1 = hasImage(arch.Val("input_modalities"))
				outImg, ok2 = hasImage(arch.Val("output_modalities"))
				if !ok1 || !ok2 {
					return nil, errDefer
				}
			}
			p := byID[id]
			if p == nil {
				p = &orModel{id: id}
				byID[id] = p
				out = append(out, p)
			}
			if n := m.Val("name"); jsTruthy(n) {
				p.name = n
			}
			if c := m.Val("context_length"); c != nil {
				p.ctx = c
			}
			p.imageIn = p.imageIn || in
			p.imageOut = p.imageOut || outImg
		}
	}
	return out, nil
}

func openRouterCatalogBase(baseURL string) string {
	return strings.TrimRight(cmp.Or(baseURL, "https://openrouter.ai/api/v1"), "/")
}

// openRouterCatalog is fetchOpenRouterModelCatalog: ok=false when neither
// catalog answered (Node throws, and the case falls back).
func (s *Service) openRouterCatalog(ctx context.Context, baseURL string, h []header) ([]*orModel, bool, error) {
	base := openRouterCatalogBase(baseURL)
	endpoints := []string{"/models", "/images/models"}
	type got struct {
		list []any
		warn string
		err  error
	}
	res := make([]got, len(endpoints))
	var wg sync.WaitGroup
	for i, ep := range endpoints {
		wg.Add(1)
		go func(i int, ep string) {
			defer wg.Done()
			r, err := s.get(ctx, base+ep, h)
			if err != nil {
				var t *thrown
				if errors.As(err, &t) {
					res[i].warn = ep + " failed: " + t.msg
				} else {
					res[i].err = err
				}
				return
			}
			if !r.ok() {
				res[i].warn = ep + " failed: " + strings.TrimSpace(ep+": HTTP "+strconv.Itoa(r.Status)+" "+r.StatusText)
				return
			}
			body, ok := s.catalogJSON(r)
			if !ok || body == nil {
				res[i].warn = ep + " failed: response body"
				return
			}
			res[i].list, _ = propOf(body, "data").([]any)
			if res[i].list == nil {
				res[i].list = []any{}
			}
		}(i, ep)
	}
	wg.Wait()
	var catalogs [][]any
	var warnings []string
	for _, g := range res {
		if g.err != nil {
			return nil, false, g.err
		}
		if s.catalogOnly && !validRouterList(g.list) {
			return nil, false, errDefer
		}
		if g.list != nil {
			catalogs = append(catalogs, g.list)
		} else {
			warnings = append(warnings, g.warn)
		}
	}
	if len(catalogs) == 0 {
		return nil, false, nil
	}
	if len(warnings) > 0 {
		log.Printf("[OpenRouter] Partial model catalog: %s", strings.Join(warnings, "; "))
	}
	models, err := mergeOpenRouter(catalogs)
	return models, err == nil, err
}

// fetchOpenRouter is the 'openrouter' case.
func (s *Service) fetchOpenRouter(ctx context.Context, row *jsonx.Object, apiKey, baseURL string) ([]fetched, error) {
	hdr := jsonx.NewObject()
	hdr.Set("Authorization", "Bearer "+apiKey)
	hdr.Set("Content-Type", "application/json")
	if raw, _ := row.Val("customHeaders").(string); raw != "" {
		if v, err := jsonx.Parse([]byte(raw)); err == nil {
			switch ch := v.(type) {
			case nil, float64, bool:
			case *jsonx.Object:
				for _, k := range ch.Keys() {
					v, ok := ch.Val(k).(string)
					if !ok {
						return nil, errDefer // undici's String() of the value
					}
					hdr.Set(k, v)
				}
			default:
				return nil, errDefer // a string or an array spreads its indexes
			}
		} else {
			log.Printf("[OpenRouter] Ignoring invalid custom headers")
		}
	}
	h := make([]header, 0, hdr.Len())
	for _, k := range hdr.Keys() {
		h = append(h, header{k, hdr.Val(k).(string)})
	}

	models, ok, err := s.openRouterCatalog(ctx, baseURL, h)
	if err != nil {
		return nil, err
	}
	if !ok {
		log.Printf("[OpenRouter] Error fetching OpenRouter models: no catalog answered")
		return s.withCaps(ctx, openRouterFallback, nil, "openrouter")
	}
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.id
	}
	caps, err := s.forAPI(ctx, ids, "openrouter")
	if err != nil {
		return nil, err
	}
	out := make([]fetched, len(models))
	for i, m := range models {
		c := caps[i].Clone()
		if jsTruthy(m.ctx) {
			c.Set("contextWindow", m.ctx)
		}
		if m.imageIn {
			c.Set("vision", true)
		}
		if m.imageOut {
			c.Set("imageOutput", true)
		}
		var name any = m.id
		if m.name != nil {
			name = m.name
		}
		out[i] = fetched{id: m.id, name: name, caps: c}
	}
	return out, nil
}

func validRouterList(list []any) bool {
	for _, item := range list {
		if id, _ := propOf(item, "id").(string); strings.TrimSpace(id) == "" {
			return false
		}
	}
	return len(list) != 0
}
