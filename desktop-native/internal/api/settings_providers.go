package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The Providers settings tab's endpoints (src/services/apiClient.ts:
// providers, plugin sign-in, MCP servers).

// ProvConfig is a ProviderConfig as GET /api/providers returns it.
// AvailableModels stays raw so an update sends back the fields this
// client does not know.
type ProvConfig struct {
	ID                     string            `json:"id"`
	Name                   string            `json:"name"`
	Type                   string            `json:"type"`
	APIKey                 string            `json:"apiKey"`
	BaseURL                string            `json:"baseURL,omitempty"`
	APIVersion             string            `json:"apiVersion,omitempty"`
	IsResponseAPI          bool              `json:"isResponseAPI,omitempty"`
	UseMaxCompletionTokens bool              `json:"useMaxCompletionTokens,omitempty"`
	CustomHeaders          string            `json:"customHeaders,omitempty"`
	ImageGenerationMode    string            `json:"imageGenerationMode,omitempty"`
	APIFormat              string            `json:"apiFormat,omitempty"`
	Icon                   string            `json:"icon,omitempty"`
	Enabled                bool              `json:"enabled"`
	AcpCommand             string            `json:"acpCommand,omitempty"`
	AcpArgs                []string          `json:"acpArgs,omitempty"`
	AcpEnv                 map[string]string `json:"acpEnv,omitempty"`
	AcpMcpServerIDs        []string          `json:"acpMcpServerIds,omitempty"`
	AcpAuthMethodID        string            `json:"acpAuthMethodId,omitempty"`
	AcpAPIProviderID       string            `json:"acpApiProviderId,omitempty"`
	AcpModelMapping        map[string]string `json:"acpModelMapping,omitempty"`
	CopilotAccountID       string            `json:"copilotAccountId,omitempty"`
	Models                 []string          `json:"models"`
	AvailableModels        []map[string]any  `json:"availableModels,omitempty"`
	// KeyRoutes are the per-model API keys (alma-releases#894), as the
	// server shows them: each key blank, HasKey when one is stored.
	KeyRoutes []ProvKeyRoute `json:"keyRoutes,omitempty"`

	PluginID             string        `json:"pluginId,omitempty"`
	AuthType             string        `json:"authType,omitempty"`
	IsAuthenticated      bool          `json:"isAuthenticated,omitempty"`
	Description          string        `json:"description,omitempty"`
	SupportsMultiAccount bool          `json:"supportsMultiAccount,omitempty"`
	Accounts             []ProvAccount `json:"accounts,omitempty"`
	SdkType              string        `json:"sdkType,omitempty"`
}

// ProvKeyRoute is one per-model API key: the models (exact ids) and
// patterns (`*` wildcards) that use APIKey instead of the provider's key.
type ProvKeyRoute struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	APIKey        string   `json:"apiKey"`
	Models        []string `json:"models"`
	ModelPatterns []string `json:"modelPatterns,omitempty"`
	HasKey        bool     `json:"hasKey,omitempty"`
}

// ProvAccount is one account of a multi-account plugin provider.
type ProvAccount struct {
	ID               string     `json:"id"`
	Email            string     `json:"email,omitempty"`
	Label            string     `json:"label,omitempty"`
	AvatarURL        string     `json:"avatarUrl,omitempty"`
	IsRateLimited    bool       `json:"isRateLimited,omitempty"`
	RateLimitResetAt float64    `json:"rateLimitResetAt,omitempty"`
	Quota            *ProvQuota `json:"quota,omitempty"`
}

// ProvQuota is an account's per-model quota.
type ProvQuota struct {
	Models []ProvQuotaModel `json:"models"`
}

// ProvQuotaModel is one model's remaining share and its reset time.
type ProvQuotaModel struct {
	Name       string  `json:"name"`
	Percentage float64 `json:"percentage"`
	ResetTime  string  `json:"resetTime"`
}

// ProvTestResult is POST /api/providers/:id/test's answer.
type ProvTestResult struct {
	Success   bool   `json:"success"`
	Error     string `json:"error,omitempty"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
	ModelID   string `json:"modelId,omitempty"`
}

// ProvAuthResult is POST /api/providers/:id/authenticate's answer.
type ProvAuthResult struct {
	Success   bool   `json:"success"`
	Error     string `json:"error,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

// ProvSignInPrompt is a link a plugin's sign-in wants opened (alma-server).
type ProvSignInPrompt struct {
	ID          string `json:"id"`
	PluginID    string `json:"pluginId"`
	Kind        string `json:"kind"` // link | callback
	URL         string `json:"url"`
	CallbackURL string `json:"callbackUrl,omitempty"`
	CreatedAt   int64  `json:"createdAt"`
}

// ProvModels is GET /api/providers/:id/models and models/fetch's answer.
type ProvModels struct {
	Data    []any            `json:"data"` // ids, or model objects from some providers
	Models  []map[string]any `json:"models,omitempty"`
	Warning string           `json:"warning,omitempty"`
	Preview bool             `json:"preview,omitzero"`
}

// ProvMCPServer is one GET /api/mcp-servers entry, as far as the ACP
// provider's server list reads it.
type ProvMCPServer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Status  string `json:"status,omitempty"`
}

// ProvError is a non-2xx answer with its {error, details}.
type ProvError struct {
	Status  int
	Message string
	Details string
}

func (e *ProvError) Error() string { return e.Message }

// provDo is do with the error's details kept, and a timeout of its own
// (authenticate waits for a browser sign-in up to 6 minutes).
func (c *Client) provDo(ctx context.Context, timeout time.Duration, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := *c.HTTP
	if timeout > 0 {
		hc.Timeout = timeout
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Details any    `json:"details"`
		}
		_ = json.Unmarshal(data, &e)
		msg := e.Error
		if msg == "" {
			msg = e.Message
		}
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		pe := &ProvError{Status: resp.StatusCode, Message: msg}
		switch d := e.Details.(type) {
		case string:
			pe.Details = d
		case nil:
		default:
			if b, err := json.Marshal(d); err == nil {
				pe.Details = string(b)
			}
		}
		return pe
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

func provPath(id string, rest ...string) string {
	p := "/api/providers/" + url.PathEscape(id)
	for _, r := range rest {
		p += "/" + r
	}
	return p
}

// ProvList is GET /api/providers with every field the tab edits.
func (c *Client) ProvList(ctx context.Context) ([]ProvConfig, error) {
	var out []ProvConfig
	return out, c.provDo(ctx, 0, http.MethodGet, "/api/providers", nil, &out)
}

// ProvCreate is POST /api/providers.
func (c *Client) ProvCreate(ctx context.Context, body map[string]any) (*ProvConfig, error) {
	var out ProvConfig
	if err := c.provDo(ctx, 0, http.MethodPost, "/api/providers", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvUpdate is PUT /api/providers/:id with a partial body; a nil value
// clears the field.
func (c *Client) ProvUpdate(ctx context.Context, id string, patch map[string]any) (*ProvConfig, error) {
	var out ProvConfig
	if err := c.provDo(ctx, 0, http.MethodPut, provPath(id), patch, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvDelete is DELETE /api/providers/:id.
func (c *Client) ProvDelete(ctx context.Context, id string) error {
	return c.provDo(ctx, 0, http.MethodDelete, provPath(id), nil, nil)
}

// ProvTest is POST /api/providers/:id/test, with a model to try or "".
func (c *Client) ProvTest(ctx context.Context, id, modelID string) (*ProvTestResult, error) {
	body := map[string]any{}
	if modelID != "" {
		body["modelId"] = modelID
	}
	var out ProvTestResult
	if err := c.provDo(ctx, 2*time.Minute, http.MethodPost, provPath(id, "test"), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvAuthenticate is POST /api/providers/:id/authenticate: a plugin
// provider's sign-in, which waits for the user up to 6 minutes.
func (c *Client) ProvAuthenticate(ctx context.Context, id string) (*ProvAuthResult, error) {
	var out ProvAuthResult
	if err := c.provDo(ctx, 6*time.Minute, http.MethodPost, provPath(id, "authenticate"), map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvLogout is POST /api/providers/:id/logout.
func (c *Client) ProvLogout(ctx context.Context, id string) error {
	return c.provDo(ctx, 0, http.MethodPost, provPath(id, "logout"), map[string]any{}, nil)
}

// ProvAccounts is GET /api/providers/:id/accounts.
func (c *Client) ProvAccounts(ctx context.Context, id string) ([]ProvAccount, error) {
	var out struct {
		Accounts []ProvAccount `json:"accounts"`
	}
	return out.Accounts, c.provDo(ctx, 0, http.MethodGet, provPath(id, "accounts"), nil, &out)
}

// ProvRemoveAccount is DELETE /api/providers/:id/accounts/:accountId.
func (c *Client) ProvRemoveAccount(ctx context.Context, id, accountID string) error {
	return c.provDo(ctx, 0, http.MethodDelete, provPath(id, "accounts", url.PathEscape(accountID)), nil, nil)
}

// ProvRefreshQuotas is POST /api/providers/:id/refresh-quotas.
func (c *Client) ProvRefreshQuotas(ctx context.Context, id string) error {
	return c.provDo(ctx, 2*time.Minute, http.MethodPost, provPath(id, "refresh-quotas"), map[string]any{}, nil)
}

// ProvModels is GET /api/providers/:id/models.
func (c *Client) ProvModels(ctx context.Context, id string) (*ProvModels, error) {
	var out ProvModels
	if err := c.provDo(ctx, 0, http.MethodGet, provPath(id, "models"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvFetchModels is POST /api/providers/:id/models/fetch: the provider's
// model list, fetched from it now.
func (c *Client) ProvFetchModels(ctx context.Context, id string) (*ProvModels, error) {
	var out ProvModels
	if err := c.provDo(ctx, 2*time.Minute, http.MethodPost, provPath(id, "models", "fetch"), map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvUpdateModels is PUT /api/providers/:id/models: the enabled model
// ids, and the whole model list when availableModels is not nil.
func (c *Client) ProvUpdateModels(ctx context.Context, id string, models []string, availableModels []map[string]any) (*ProvConfig, error) {
	if models == nil {
		models = []string{}
	}
	body := map[string]any{"models": models}
	if availableModels != nil {
		body["availableModels"] = availableModels
	}
	var out ProvConfig
	if err := c.provDo(ctx, 0, http.MethodPut, provPath(id, "models"), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvSignInPrompts is GET /api/plugin-sign-in/prompts.
func (c *Client) ProvSignInPrompts(ctx context.Context) ([]ProvSignInPrompt, error) {
	var out struct {
		Prompts []ProvSignInPrompt `json:"prompts"`
	}
	return out.Prompts, c.provDo(ctx, 0, http.MethodGet, "/api/plugin-sign-in/prompts", nil, &out)
}

// ProvCompleteSignIn is POST /api/plugin-sign-in/prompts/:id/complete.
func (c *Client) ProvCompleteSignIn(ctx context.Context, promptID, callbackURL string) error {
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	err := c.provDo(ctx, 0, http.MethodPost, "/api/plugin-sign-in/prompts/"+url.PathEscape(promptID)+"/complete", map[string]any{"callbackUrl": callbackURL}, &out)
	if err == nil && !out.OK && out.Error != "" {
		return &ProvError{Message: out.Error}
	}
	return err
}

// ProvCancelSignIn is POST /api/plugin-sign-in/prompts/:id/cancel.
func (c *Client) ProvCancelSignIn(ctx context.Context, promptID string) error {
	return c.provDo(ctx, 0, http.MethodPost, "/api/plugin-sign-in/prompts/"+url.PathEscape(promptID)+"/cancel", map[string]any{}, nil)
}

// ProvMCPServers is GET /api/mcp-servers.
func (c *Client) ProvMCPServers(ctx context.Context) ([]ProvMCPServer, error) {
	var out []ProvMCPServer
	return out, c.provDo(ctx, 0, http.MethodGet, "/api/mcp-servers", nil, &out)
}
