package providers

import (
	"context"
	"net/url"
	"strings"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

const maxCatalogPages = 100

func catalogProtocol(row *jsonx.Object) string {
	typ, _ := row.Val("type").(string)
	if typ == "custom" && row.Val("apiFormat") == "anthropic" {
		return "anthropic"
	}
	if typ == "cloudflare-ai-gateway" {
		base, _ := row.Val("baseURL").(string)
		base = strings.ToLower(base)
		if strings.Contains(base, "/anthropic") {
			return "anthropic"
		}
		if strings.Contains(base, "/google") {
			return "google"
		}
	}
	return typ
}

// Only explicit Google and Anthropic protocols may continue. The response
// supplies an opaque query value, never a destination or new credentials.
func (s *Service) catalogPages(ctx context.Context, protocol, endpoint string, headers []header, res *fetchResult) (any, bool) {
	field, param := "data", "after_id"
	switch protocol {
	case "google":
		field, param = "models", "pageToken"
	case "anthropic":
	default:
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
		if !ok || len(items) == 0 {
			return nil, false
		}
		cursor, valid := pageCursor(protocol, data)
		if !valid || seen[cursor] {
			return nil, false
		}
		if page == 0 && cursor == "" {
			// Keep existing single-page projections (linked aliases, manual previews).
			return data, true
		}
		for _, item := range items {
			id, _ := propOf(item, "id").(string)
			if protocol == "google" {
				name, _ := propOf(item, "name").(string)
				id = strings.TrimPrefix(name, "models/")
			}
			if jsonx.TrimJS(id) == "" {
				return nil, false
			}
		}
		all = append(all, items...)
		if cursor == "" {
			result := jsonx.NewObject()
			result.Set(field, all)
			return result, true
		}
		if page+1 == maxCatalogPages || len(cursor) > 8192 {
			return nil, false
		}
		seen[cursor] = true
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, false
		}
		q := u.Query()
		q.Set(param, cursor)
		u.RawQuery = q.Encode()
		res, err = s.get(ctx, u.String(), headers)
		if err != nil {
			return nil, false
		}
	}
	return nil, false
}

func pageCursor(protocol string, data any) (string, bool) {
	token, more := propOf(data, "nextPageToken"), propOf(data, "has_more")
	if protocol == "google" {
		if jsonx.Truthy(more) {
			return "", false
		}
		cursor, ok := token.(string)
		return cursor, token == nil || ok && (cursor == "" || jsonx.TrimJS(cursor) != "")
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
