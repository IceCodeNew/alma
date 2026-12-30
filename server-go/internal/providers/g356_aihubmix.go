package providers

import (
	"context"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// G356: AIHubMix's model list, named from its detailed catalog.

// AihubmixOpenAIBaseURL is AIHUBMIX_OPENAI_BASE_URL (shared/lib/aihubmix.ts).
const AihubmixOpenAIBaseURL = "https://api.inferera.com/v1"

var legacyAihubmixURLs = map[string]bool{"https://aihubmix.com": true, "https://aihubmix.com/v1": true}

// AihubmixOpenAIBase is resolveAihubmixOpenAIBaseURL.
func AihubmixOpenAIBase(baseURL string) string {
	n := trailingSlashes.ReplaceAllString(jsonx.TrimJS(baseURL), "")
	if n == "" || legacyAihubmixURLs[n] {
		return AihubmixOpenAIBaseURL
	}
	return n
}

// aihubmixFallbackIDs are the case's fallbackModels.
var aihubmixFallbackIDs = []string{"gpt-4o-mini", "gpt-4o", "claude-3-5-sonnet-20241022", "gemini-1.5-pro", "deepseek-chat"}

// aihubmixMetaSource is getAihubmixModelMetadata's name and description
// (modelcaps.Catalog.AihubmixMeta).
type aihubmixMetaSource interface {
	AihubmixMeta(ctx context.Context, id string) (name, description string, found bool)
}

// fetchAihubmix is fetchProviderModels' aihubmix case: every failure
// falls back to the fixed list.
func (s *Service) fetchAihubmix(ctx context.Context, apiKey, baseURL string) ([]fetched, *early, error) {
	meta, ok := s.Caps.(aihubmixMetaSource)
	if !ok {
		return nil, nil, errDefer
	}
	h := append(bearer(apiKey), header{"APP-Code", "OJQA1051"})
	return s.standard(ctx, false, "aihubmix", AihubmixOpenAIBase(baseURL)+"/models", h,
		func(data any) ([]fetched, error) {
			if data == nil {
				return nil, typeError() // data.data of null
			}
			d := propOf(data, "data")
			if !jsonx.Truthy(d) {
				return []fetched{}, nil // `data.data || []`
			}
			arr, ok := d.([]any)
			if !ok {
				return nil, typeError() // .map is not a function
			}
			ids := make([]string, len(arr))
			names := make([]any, len(arr))
			descs := make([]string, len(arr))
			for i, e := range arr {
				if e == nil {
					return nil, typeError()
				}
				_, isObj := jsonx.AsObject(e)
				id, _ := propOf(e, "id").(string)
				if !isObj || id == "" {
					return nil, errDefer // Node would store a model without a string id
				}
				name, desc, found := meta.AihubmixMeta(ctx, id)
				if !found || name == "" {
					name = id
				}
				ids[i], names[i], descs[i] = id, name, desc
			}
			list, err := s.withCaps(ctx, ids, names, "aihubmix")
			if err != nil {
				return nil, err
			}
			for i := range list {
				list[i].description = descs[i]
			}
			return list, nil
		},
		func() ([]fetched, error) { return s.withCaps(ctx, aihubmixFallbackIDs, nil, "aihubmix") })
}
