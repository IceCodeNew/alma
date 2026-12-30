package nodebridge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// call posts body to a bridge endpoint and returns its decoded JSON answer.
func (c *Client) call(ctx context.Context, path string, body any) (any, error) {
	return c.callWith(ctx, c.HTTP, path, body)
}

// callWith is call through hc (turnHTTP for calls with no deadline of their own).
func (c *Client) callWith(ctx context.Context, hc *http.Client, path string, body any) (any, error) {
	addr := c.addrFor(ctx)
	if addr == "" {
		return nil, fmt.Errorf("nodebridge: Node server is not running")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+path, bytes.NewReader(jsonx.Marshal(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(SecretHeader, c.Secret)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if len(data) > 4096 {
			data = data[:4096]
		}
		return nil, fmt.Errorf("nodebridge: %s: HTTP %d %s", path, resp.StatusCode, data)
	}
	return jsonx.Parse(data)
}

// PluginProviders returns what GET /api/providers lists for the plugin
// providers (getPluginProvidersForAPI).
func (c *Client) PluginProviders(ctx context.Context) ([]any, error) {
	return c.list(ctx, "/__alma_go/plugin-providers")
}

// PluginProvidersEmpty reports that Node's plugin provider registry is
// empty (its count, not getPluginProvidersForAPI's filtered list): from
// Go's own enabled-plugin set (G1), else the last word Node gave while
// still fresh, else by asking. An error is false (not known empty).
func (c *Client) PluginProvidersEmpty(ctx context.Context) bool {
	if c.goEmpty(ctx) || c.plugins.knownEmpty(time.Now()) {
		return true
	}
	if c.idle() && c.PluginCache != nil { // G46
		if _, count, ok := c.PluginCache.Get(ctx, "/__alma_go/plugin-providers"); ok {
			return count == 0
		}
	}
	if _, err := c.list(ctx, "/__alma_go/plugin-providers"); err != nil {
		return false
	}
	return c.plugins.knownEmpty(time.Now())
}

// PluginModels returns what GET /api/models lists for the plugin providers.
func (c *Client) PluginModels(ctx context.Context) ([]any, error) {
	return c.list(ctx, "/__alma_go/plugin-models")
}

// list is a plugin list from Node: none, without asking, while Go's
// enabled-plugin set rules out every provider (G1) or Node last said its
// registry was empty (pluginSet).
func (c *Client) list(ctx context.Context, path string) ([]any, error) {
	if c.goEmpty(ctx) || c.plugins.knownEmpty(time.Now()) {
		return []any{}, nil
	}
	if c.idle() && c.PluginCache != nil { // G46: dormant plugins' last answer
		if l, _, ok := c.PluginCache.Get(ctx, path); ok {
			return jsonx.DeepClone(l).([]any), nil
		}
	}
	v, err := c.call(ctx, path, jsonx.NewObject())
	if err != nil {
		return nil, err
	}
	o, _ := jsonx.AsObject(v)
	if o == nil {
		return nil, fmt.Errorf("nodebridge: %s: bad answer", path)
	}
	l, ok := o.Val("data").([]any)
	if !ok {
		return nil, fmt.Errorf("nodebridge: %s: bad answer", path)
	}
	c.plugins.noteAnswer(o)
	if c.PluginCache != nil && o.Val("settled") == true {
		count, _ := o.Val("count").(float64)
		c.PluginCache.Put(ctx, path, jsonx.DeepClone(l).([]any), int(count))
	}
	return l, nil
}

// PluginListCache (G46) keeps the plugin list answers of a Node whose
// plugins are all dormant.
type PluginListCache interface {
	// Get is path's kept answer and its registry count, when it still holds.
	Get(ctx context.Context, path string) (list []any, count int, ok bool)
	// Put keeps a settled answer.
	Put(ctx context.Context, path string, list []any, count int)
}

// ProviderModelsWritten tells Node a provider's model list changed (PUT
// /api/providers/:id/models): the usage-stats cache must recost, and the
// models whose options the user edited (forget: "providerId:modelId")
// lose the image refusal Node remembered for them this session
// (imageRejectingModels.forget, as Node's updateProviderModels).
func (c *Client) ProviderModelsWritten(ctx context.Context, forget []string) error {
	if c.idle() {
		return nil // no usage-stats cache or image refusals yet
	}
	b := jsonx.NewObject()
	b.Set("usageStats", true)
	if len(forget) > 0 {
		l := make([]any, len(forget))
		for i, k := range forget {
			l[i] = k
		}
		b.Set("forgetImageRejections", l)
	}
	return c.post(ctx, "/__alma_go/providers-written", b)
}

// MagpieChanged hands configuration writes to the Node clock without sending provider data.
func (c *Client) MagpieChanged(ctx context.Context) error {
	body := jsonx.NewObject()
	body.Set("magpieChanged", true)
	return c.post(ctx, "/__alma_go/providers-written", body)
}

// SecretsWritten tells Node the Go server changed the secrets table (B52):
// secretsService drops its decrypted-value cache.
func (c *Client) SecretsWritten(ctx context.Context) error {
	if c.idle() {
		return nil // no decrypted-value cache yet
	}
	return c.post(ctx, "/__alma_go/secrets-written", jsonx.NewObject())
}

// UsagePricing is GET /api/usage/stats's lookups into Node (B53): whether
// the price list is loaded (a load starts when it is not), each model's
// resolveModelPricing (nil when none, all nil while loading) and each
// provider id's registered plugin-provider name (nil when it is not one).
func (c *Client) UsagePricing(ctx context.Context, models, providerIDs []string) (ready bool, pricing, plugins []any, err error) {
	strs := func(l []string) []any {
		out := make([]any, len(l))
		for i, s := range l {
			out[i] = s
		}
		return out
	}
	b := jsonx.NewObject()
	b.Set("models", strs(models))
	b.Set("providerIds", strs(providerIDs))
	v, err := c.call(ctx, "/__alma_go/usage-pricing", b)
	if err != nil {
		return false, nil, nil, err
	}
	o, _ := jsonx.AsObject(v)
	if o == nil {
		return false, nil, nil, fmt.Errorf("nodebridge: usage-pricing: bad answer")
	}
	if e, ok := o.Val("error").(string); ok {
		return false, nil, nil, fmt.Errorf("nodebridge: usage-pricing: %s", e)
	}
	ready, ok1 := o.Val("ready").(bool)
	pricing, ok2 := o.Val("pricing").([]any)
	plugins, ok3 := o.Val("plugins").([]any)
	if !ok1 || !ok2 || !ok3 || len(pricing) != len(models) || len(plugins) != len(providerIDs) {
		return false, nil, nil, fmt.Errorf("nodebridge: usage-pricing: bad answer")
	}
	return ready, pricing, plugins, nil
}
