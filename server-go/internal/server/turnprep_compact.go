package server

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/yetone/alma/server-go/internal/acpsession"
	"github.com/yetone/alma/server-go/internal/embeddings"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/providers"
	"github.com/yetone/alma/server-go/internal/turnprep"
	"github.com/yetone/alma/server-go/internal/turns"
	"github.com/yetone/alma/server-go/internal/visionmem"
)

// turnCompactInputs (G7 step 4.2d) builds prepareTurnRequest's
// autoCompactSettings and, with compaction on, its contextWindow:
// resolveModelCapabilities for a database provider (the row's
// capabilityOverrides over its stored capabilities,
// getModelCapabilitiesWithOverrides) through effectiveContextWindow. The
// chat's own window (metadata.contextWindows) comes before the model's.
func (s *Server) turnCompactInputs(ctx context.Context, db *sql.DB, threadID, providerID, modelID string) *turnprep.Compact {
	c := &turnprep.Compact{}
	var settings *jsonx.Object
	var raw string
	switch err := db.QueryRowContext(ctx, `SELECT settings_data FROM app_settings WHERE id = 'default'`).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		c.SettingsWhy, c.WindowWhy = "settings row: "+err.Error(), "settings row"
		return c
	default:
		v, err := jsonx.Parse([]byte(raw))
		if err != nil {
			c.SettingsWhy, c.WindowWhy = "settings row: bad JSON", "settings row"
			return c
		}
		settings, _ = jsonx.AsObject(v)
		if settings == nil && v != nil {
			c.SettingsWhy, c.WindowWhy = "settings that are not an object", "settings row"
			return c
		}
	}
	c.Settings = turnprep.AutoCompact(settings)
	// Match resolveCompactionSettings: a missing provider row means use the
	// conversation model for this request, without changing the saved choice.
	sm, _ := c.Settings.Val("summaryModel").(string)
	if pid, _, ok := embeddings.ParseModelString(sm); ok && !strings.HasPrefix(pid, "plugin:") {
		var one int
		err := db.QueryRowContext(ctx, `SELECT 1 FROM providers WHERE id = ?`, pid).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			c.Settings.Set("summaryModel", nil)
		}
	}
	if c.Settings.Val("enabled") != true {
		return c // no window
	}
	switch {
	case modelID == "":
		c.WindowWhy = "no modelId"
	case providerID == "":
		c.WindowWhy = "no providerId"
	case s.Caps == nil:
		c.WindowWhy = "no capability table"
	}
	if c.WindowWhy != "" {
		return c
	}
	caps, why := s.turnCaps(ctx, db, threadID, providerID, modelID)
	if why != "" {
		c.WindowWhy = why
		return c
	}
	declared := 0.0
	if caps != nil {
		switch v := caps.Val("contextWindow").(type) {
		case nil:
		case float64:
			declared = v
		default:
			c.WindowWhy = "a context window that is not a number"
			return c
		}
	}
	w, ok := turnprep.EffectiveContextWindow(turnprep.ObservedLimits(s.cfg.DataDir), turnprep.LimitKey(providerID, modelID), declared)
	if !ok {
		c.WindowWhy = "an observed limit JavaScript reads otherwise"
		return c
	}
	c.Window = &w
	if caps != nil {
		switch v := caps.Val("maxOutputTokens").(type) {
		case nil:
		case float64:
			c.OutputLimit = &v
		default:
			c.OutputWhy = "a max output that is not a number"
		}
	}
	return c
}

// turnCaps is resolveModelCapabilities for a database provider (the row's
// capabilityOverrides over its stored capabilities,
// getModelCapabilitiesWithOverrides), or why not. With a threadID, a window
// set for that chat comes before the model's own.
func (s *Server) turnCaps(ctx context.Context, db *sql.DB, threadID, providerID, modelID string) (*jsonx.Object, string) {
	row, err := providers.ByID(ctx, db, providerID)
	if err != nil {
		return nil, "provider row: " + err.Error()
	}
	if row == nil {
		return nil, "no provider row (a plugin or built-in provider)"
	}
	row = providers.ForChat(ctx, db, threadID, row, providerID, modelID)
	pt, _ := row.Val("type").(string)
	opts := jsonx.NewObject()
	var stored *jsonx.Object
	if models, ok := row.Val("availableModels").([]any); ok {
		for _, m := range models {
			mo, ok := jsonx.AsObject(m)
			if !ok || mo.Val("id") != modelID {
				continue
			}
			stored = mo
			if mo.Has("capabilityOverrides") {
				opts.Set("userCapabilities", mo.Val("capabilityOverrides"))
			}
			if auto, ok := jsonx.AsObject(mo.Val("capabilities")); ok && len(auto.Keys()) > 0 {
				opts.Set("autoCapabilities", auto)
			}
			break
		}
	}
	opts.Set("forApiResponse", false)
	if providers.IsMagpieProviderRow(row) {
		opts.Set("gatewayTakesTools", true)
	}
	res, err := s.Caps.Run(ctx, true, []modelcaps.Op{{Fn: "withOverrides", ModelID: modelID, ProviderType: pt, Options: opts}})
	if err != nil || len(res) != 1 {
		return nil, "capabilities: " + errString(err)
	}
	caps, _ := jsonx.AsObject(res[0])
	if strings.ToLower(jsonx.TrimJS(pt)) == "acp" {
		return s.acpCaps(ctx, row, stored, providerID, modelID, caps)
	}
	return caps, ""
}

// acpCaps is withAcpContextWindow (G279c): an ACP model's window is the
// user's override, the one its agent reported, Claude Code's long-context
// marker, the declared one, or Claude Code's configured one.
func (s *Server) acpCaps(ctx context.Context, row, stored *jsonx.Object, providerID, modelID string, caps *jsonx.Object) (*jsonx.Object, string) {
	in := acpsession.ContextWindowInput{ProviderID: providerID, ModelID: modelID}
	acpCommand, _ := row.Val("acpCommand").(string)
	var args []string
	if l, ok := row.Val("acpArgs").([]any); ok {
		for _, a := range l {
			if a, ok := a.(string); ok {
				args = append(args, a)
			}
		}
	}
	in.IsClaudeCode = acpsession.IsClaudeCodeAcp(acpCommand, args)
	num := func(v any) (int, string) {
		switch n := v.(type) {
		case nil:
			return 0, ""
		case float64:
			if n != float64(int(n)) {
				return 0, "an ACP context window that is not a whole number"
			}
			return int(n), ""
		}
		return 0, "an ACP context window that is not a number"
	}
	var why string
	if caps != nil {
		if in.Declared, why = num(caps.Val("contextWindow")); why != "" {
			return nil, why
		}
	}
	capsWindow := in.Declared
	if stored != nil {
		in.Description, _ = stored.Val("description").(string)
		// The stored window is what the catalog said when the list was
		// fetched, for the model the alias meant then: `haiku` was Haiku 4.5
		// (200K) under the adapter's bundled Claude Code and is Haiku 5.5 (1M)
		// under the user's own (Discord: Kotori0629). The row's current name
		// and description say which.
		if in.IsClaudeCode && s.Caps != nil {
			name, _ := stored.Val("name").(string)
			if res, err := s.Caps.Run(ctx, false, []modelcaps.Op{{Fn: "acpCatalog", ModelID: modelID, Description: in.Description, Name: name}}); err == nil && len(res) == 1 {
				if cat, ok := jsonx.AsObject(res[0]); ok {
					if w, why := num(cat.Val("contextWindow")); why == "" && w > 0 {
						in.Declared = w
					}
				}
			}
		}
		if o, ok := jsonx.AsObject(stored.Val("capabilityOverrides")); ok {
			if in.UserOverride, why = num(o.Val("contextWindow")); why != "" {
				return nil, why
			}
		}
	}
	w, ok := acpsession.ResolveContextWindow(in, acpsession.ReportedWindows(s.cfg.DataDir))
	if !ok || w == capsWindow {
		return caps, ""
	}
	out := jsonx.NewObject()
	if caps != nil {
		for _, k := range caps.Keys() {
			out.Set(k, caps.Val(k))
		}
	}
	out.Set("contextWindow", float64(w))
	return out, ""
}

func errString(err error) string {
	if err == nil {
		return "no result"
	}
	return err.Error()
}

// turnInsertOptions (G7 step 4.2e) is computeInsertOptions read when
// turn_run arrives: the retried row's place, else after the thread's
// active path.
func (s *Server) turnInsertOptions(threadID, retryOf string) (*jsonx.Object, string) {
	db := s.DB()
	if db == nil {
		return nil, "no database"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if retryOf != "" {
		var parent, slot sql.NullString
		var depth sql.NullFloat64
		err := db.QueryRowContext(ctx, `SELECT parent_id, slot_id, depth FROM chat_messages WHERE id = ?`, retryOf).Scan(&parent, &slot, &depth)
		if err != nil {
			return nil, "retried row: " + err.Error()
		}
		if !depth.Valid {
			return nil, "a retried row without a depth"
		}
		ns := func(v sql.NullString) *string {
			if !v.Valid {
				return nil
			}
			return &v.String
		}
		return turnprep.RetryInsert(ns(parent), ns(slot), depth.Float64, retryOf), ""
	}
	var meta sql.NullString
	switch err := db.QueryRowContext(ctx, `SELECT metadata FROM chat_threads WHERE id = ?`, threadID).Scan(&meta); {
	case errors.Is(err, sql.ErrNoRows):
		return turnprep.AppendInsert(nil), ""
	case err != nil:
		return nil, "thread row: " + err.Error()
	}
	if !meta.Valid {
		return turnprep.AppendInsert(nil), ""
	}
	v, err := jsonx.Parse([]byte(meta.String))
	if err != nil {
		return nil, "thread metadata: bad JSON"
	}
	return turnprep.AppendInsert(v), ""
}

// turnMaxOutInputs (G7 step 4.2f) is prepareTurnRequest's
// TurnMaxOutputTokensRequest for a database provider: the effective provider
// type (opencode-go's model format, kimi-coding-plan's anthropic) and
// mergedModelCapabilities' maxOutputTokens.
func (s *Server) turnMaxOutInputs(ctx context.Context, db *sql.DB, providerID, modelID string) (*jsonx.Object, string) {
	m, why := s.turnMergedCaps(ctx, db, providerID, modelID)
	if why != "" {
		return nil, why
	}
	var caps *float64
	if m.caps != nil {
		switch v := m.caps.Val("maxOutputTokens").(type) {
		case nil:
		case float64:
			caps = &v
		default:
			return nil, "a maxOutputTokens that is not a number"
		}
	}
	return turnprep.MaxOutRequest(modelID, m.pt, m.effective, m.overrideSet, caps), ""
}

// mergedCaps is prepareTurnRequest's mergedModelCapabilities for a
// database provider, with the types it was read under.
type mergedCaps struct {
	caps          *jsonx.Object
	pt, effective string // the row's type; effectiveProviderType
	overrideSet   bool   // the user's overrides set maxOutputTokens
}

// turnMergedCaps is getModelCapabilitiesWithOverrides(modelId,
// effectiveProviderType || provider.type, {userCapabilities:
// capabilityOverrides, autoCapabilities: the stored capabilities}) for a
// database provider (opencode-go's model format, kimi-coding-plan's
// anthropic), or why not.
func (s *Server) turnMergedCaps(ctx context.Context, db *sql.DB, providerID, modelID string) (*mergedCaps, string) {
	switch {
	case modelID == "":
		return nil, "no modelId"
	case providerID == "":
		return nil, "no providerId"
	case s.Caps == nil:
		return nil, "no capability table"
	}
	row, err := providers.ByID(ctx, db, providerID)
	if err != nil {
		return nil, "provider row: " + err.Error()
	}
	if row == nil {
		return nil, "no provider row (a plugin or built-in provider)"
	}
	pt, ok := row.Val("type").(string)
	if !ok {
		return nil, "a provider type that is not a string"
	}
	effective := pt
	switch pt {
	case "opencode-go":
		effective = "custom"
		if turns.OpenCodeGoFormat(modelID, string(jsonx.Marshal(row.Val("availableModels")))) == "anthropic" {
			effective = "anthropic"
		}
	case "kimi-coding-plan":
		effective = "anthropic"
	}
	opts := jsonx.NewObject()
	overrideSet := false
	if models, ok := row.Val("availableModels").([]any); ok {
		for _, m := range models {
			mo, ok := jsonx.AsObject(m)
			if !ok || mo.Val("id") != modelID {
				continue
			}
			if ov, ok := jsonx.AsObject(mo.Val("capabilityOverrides")); ok {
				overrideSet = ov.Has("maxOutputTokens")
			}
			if mo.Has("capabilityOverrides") {
				opts.Set("userCapabilities", mo.Val("capabilityOverrides"))
			}
			if auto, ok := jsonx.AsObject(mo.Val("capabilities")); ok && len(auto.Keys()) > 0 {
				opts.Set("autoCapabilities", auto)
			}
			break
		}
	}
	opts.Set("forApiResponse", false)
	if providers.IsMagpieProviderRow(row) {
		opts.Set("gatewayTakesTools", true)
	}
	capsType := effective
	if capsType == "" {
		capsType = pt
	}
	res, err := s.Caps.Run(ctx, true, []modelcaps.Op{{Fn: "withOverrides", ModelID: modelID, ProviderType: capsType, Options: opts}})
	if err != nil || len(res) != 1 {
		return nil, "capabilities: " + errString(err)
	}
	m := &mergedCaps{pt: pt, effective: effective, overrideSet: overrideSet}
	m.caps, _ = jsonx.AsObject(res[0])
	return m, ""
}

// turnVisionInputs (G7 (d) step 1) is prepareTurnRequest's turnVisionInput:
// false for a model Go's turns saw refuse images (G282, visionmem), else
// mergedModelCapabilities.vision (nil: undefined), or why Go cannot read it.
func (s *Server) turnVisionInputs(ctx context.Context, db *sql.DB, providerID, modelID string) (*bool, string) {
	if visionmem.Default.Has(providerID + ":" + modelID) {
		no := false // G282: refused images this session (imageRejectingModels)
		return &no, ""
	}
	m, why := s.turnMergedCaps(ctx, db, providerID, modelID)
	if why != "" {
		return nil, why
	}
	if m.caps == nil {
		return nil, ""
	}
	switch v := m.caps.Val("vision").(type) {
	case nil:
		if m.caps.Has("vision") {
			return nil, "a vision capability of null"
		}
		return nil, ""
	case bool:
		return &v, ""
	default:
		return nil, "a vision capability that is not a boolean"
	}
}
