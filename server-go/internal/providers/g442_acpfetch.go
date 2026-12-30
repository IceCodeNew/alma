package providers

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/yetone/alma/server-go/internal/acpsession"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/modelcaps"
)

// G442: POST /api/providers/:id/models/fetch for an ACP provider, run in Go
// while Go runs the ACP agents: the linked API provider's model list for
// Claude Code and Codex, else (or when that fails) one session of a
// throwaway agent and the models it offers. ALMA_NODE_ACP_FETCH=1 leaves
// it to Node.

func (s *Service) acpFetchInGo() bool {
	return os.Getenv("ALMA_NODE_ACP_FETCH") != "1"
}

// fetchACP is fetchProviderModels' case 'acp'.
func (s *Service) fetchACP(ctx context.Context, db *sql.DB, row, lp *jsonx.Object) ([]fetched, *early, error) {
	if !jsonx.Truthy(row.Val("acpCommand")) {
		return nil, &early{400, errorBody("ACP command is required for ACP providers")}, nil
	}
	acpCommand, ok := row.Val("acpCommand").(string)
	if !ok {
		return nil, nil, httpx.DeferBecause("acp command not a string")
	}
	linkedID, ok := stringOrFalsy(row.Val("acpApiProviderId"))
	if !ok {
		return nil, nil, httpx.DeferBecause("acp linked provider id")
	}
	if linkedID != "" && (acpCommand == "claude-code-acp" || acpCommand == "codex-acp") {
		if lp == nil || lp.Val("enabled") != true {
			return nil, &early{400, errorBody("Linked provider unavailable")}, nil
		}
		list, ok, err := s.acpLinkedModels(ctx, acpCommand, lp)
		if errors.Is(err, errIncompleteLinkedCatalog) {
			return nil, &early{502, errorBody("Cannot list models for this linked provider")}, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if ok {
			return uniqueFetched(list), nil, nil
		}
		// A vendor CLI defaults to its own API. Never pass another vendor's key to it.
		if !(acpCommand == "claude-code-acp" && lp.Val("type") == "anthropic" || acpCommand == "codex-acp" && lp.Val("type") == "openai") {
			return nil, &early{502, errorBody("Cannot list models for this linked provider")}, nil
		}
	}
	if s.ACPDiscover == nil {
		return nil, nil, httpx.DeferBecause("provider type acp")
	}
	run, ok := s.ACPDiscover(ctx, db, row)
	if !ok {
		return nil, nil, httpx.DeferBecause("acp launch")
	}
	b, err := run()
	if err != nil {
		return nil, acpDiscoverAnswer(acpCommand, err), nil
	}
	list, err := s.discoveredModels(ctx, b, acpCommand, row.Val("acpArgs"))
	if err != nil {
		return nil, nil, err
	}
	return uniqueFetched(list), nil, nil
}

// A linked catalog write changes only availableModels, not the source of an ACP request.
func linkedRevision(row *jsonx.Object) string {
	config := row.Clone()
	config.Delete("availableModels")
	return jsonx.MarshalString(config)
}

// Resolve by provider, never by agent. Unknown types and missing custom bases have no trusted destination.
func linkedCatalogRequest(cmd string, lp *jsonx.Object) ([]string, []header, error) {
	key, _ := lp.Val("apiKey").(string)
	base, ok := stringOrFalsy(lp.Val("baseURL"))
	if !ok || !isASCII(base) || len(SplitAPIKeys(key)) != 1 || (cmd != "claude-code-acp" && cmd != "codex-acp") {
		return nil, nil, nil
	}
	if base != "" {
		base = strings.TrimRight(strings.TrimSpace(base), "/")
		if _, valid := parseFetchURL(base); !valid {
			return nil, nil, nil
		}
	}
	h := bearer(key)
	switch lp.Val("type") {
	case "openai":
		return gatewayCatalogRequest(lp, key, cmp.Or(base, "https://api.openai.com/v1"))
	case "custom":
		if base == "" {
			return nil, nil, nil
		}
		return gatewayCatalogRequest(lp, key, base)
	case "anthropic":
		if cmd != "claude-code-acp" {
			return nil, nil, nil
		}
		base = cmp.Or(base, "https://api.anthropic.com")
		if !strings.HasSuffix(base, "/v1") {
			base += "/v1"
		}
		h = anthropicHeaders(key)
	case "zai-coding-plan":
		if cmd != "claude-code-acp" {
			return nil, nil, nil
		}
		base = cmp.Or(base, zaiCodingBase)
	case "kimi-coding-plan":
		if cmd != "claude-code-acp" {
			return nil, nil, nil
		}
		base = cmp.Or(base, "https://api.kimi.com/coding/v1")
	case "moonshot":
		base = cmp.Or(base, "https://api.moonshot.cn/v1")
	case "volcengine":
		base = cmp.Or(base, "https://ark.cn-beijing.volces.com/api/v3")
	case "deepseek":
		base = cmp.Or(base, "https://api.deepseek.com")
	case "openrouter":
		return gatewayCatalogRequest(lp, key, openRouterCatalogBase(base))
	case "aihubmix":
		base = AihubmixOpenAIBase(base)
		h = append(h, header{"APP-Code", "OJQA1051"})
	default:
		return nil, nil, nil
	}
	return []string{base + "/models"}, h, nil
}

var errIncompleteLinkedCatalog = errors.New("incomplete linked catalog")

// Both timer and manual reads use the same destinations. Only the latter may launch a native agent.
func (s *Service) acpLinkedModels(ctx context.Context, acpCommand string, lp *jsonx.Object) ([]fetched, bool, error) {
	typ := catalogProtocol(lp)
	key, _ := lp.Val("apiKey").(string)
	keys := SplitAPIKeys(key)
	if len(keys) < 2 {
		if len(keys) == 1 && keys[0] != key {
			lp = lp.Clone()
			lp.Set("apiKey", keys[0])
		}
		return s.acpLinkedKey(ctx, acpCommand, lp, typ)
	}
	// Only paginated Anthropic links already support multiple keys on a timer.
	if s.catalogOnly && typ != "anthropic" {
		return nil, false, nil
	}
	var all []fetched
	for _, key := range keys {
		source := lp.Clone()
		source.Set("apiKey", key)
		list, ok, err := s.acpLinkedKey(ctx, acpCommand, source, typ)
		if !ok || err != nil || len(list) == 0 {
			if typ == "anthropic" || ctx.Err() != nil {
				return nil, false, errIncompleteLinkedCatalog
			}
			s.preview = true
			continue
		}
		all = append(all, list...)
	}
	if len(all) == 0 {
		// Never hand a combined key to a native agent as a fallback.
		return nil, false, errIncompleteLinkedCatalog
	}
	return all, true, nil
}

func (s *Service) acpLinkedKey(ctx context.Context, acpCommand string, lp *jsonx.Object, protocol string) ([]fetched, bool, error) {
	urls, h, err := linkedCatalogRequest(acpCommand, lp)
	if err != nil || len(urls) == 0 {
		return nil, false, err
	}
	claude := acpCommand == "claude-code-acp"
	var res *fetchResult
	var u string
	for _, u = range urls {
		res, err = s.get(ctx, u, h)
		if err != nil || res.ok() {
			break
		}
	}
	if err != nil {
		var th *thrown
		if errors.As(err, &th) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !res.ok() {
		return nil, false, nil
	}
	data, ok := s.catalogPages(ctx, protocol, u, h, res)
	if !ok {
		return nil, false, errIncompleteLinkedCatalog
	}
	if data == nil {
		return nil, false, nil // data.data throws on null
	}
	var models any = []any{} // a list or a scalar has no data: no models
	if d, ok := jsonx.AsObject(data); ok {
		if v := d.Val("data"); jsonx.Truthy(v) {
			models = v
		} else if v := d.Val("models"); jsonx.Truthy(v) {
			models = v
		}
	}
	arr, ok := models.([]any)
	if !ok {
		return nil, false, nil
	}
	out := make([]fetched, 0, len(arr))
	for _, e := range arr {
		m, ok := jsonx.AsObject(e)
		if !ok {
			if e == nil {
				return nil, false, nil // m.id throws
			}
			return nil, false, httpx.DeferBecause("acp linked model shape")
		}
		var id any = m.Val("id")
		if !jsonx.Truthy(id) {
			id = m.Val("name")
		}
		sid, ok := id.(string)
		if !ok || sid == "" {
			return nil, false, httpx.DeferBecause("acp linked model id")
		}
		caps := jsonx.NewObject()
		var name any = sid
		if claude {
			name = firstTruthy(m.Val("display_name"), m.Val("name"), m.Val("id"))
			rawID, _ := m.Val("id").(string)
			caps.Set("vision", strings.Contains(rawID, "vision"))
		}
		caps.Set("streaming", true)
		caps.Set("functionCalling", true)
		out = append(out, fetched{id: sid, name: name, caps: caps})
	}
	return out, true, nil
}

// firstTruthy is an || chain: the first truthy value, else the last.
func firstTruthy(vs ...any) any {
	for _, v := range vs {
		if jsonx.Truthy(v) {
			return v
		}
	}
	return vs[len(vs)-1]
}

// acpDiscoverAnswer is the discovery catch's 500: what the agent said as it
// is, else not found or timed out with the install hint, else the error.
func acpDiscoverAnswer(acpCommand string, err error) *early {
	msg := err.Error()
	var said interface{ AcpAgentSaid() bool }
	if errors.As(err, &said) && said.AcpAgentSaid() {
		return &early{500, errorBody(msg)}
	}
	has := func(subs ...string) bool {
		for _, sub := range subs {
			if strings.Contains(msg, sub) {
				return true
			}
		}
		return false
	}
	timeout := has("Timeout:", "did not respond")
	notFound := timeout || has("ENOENT", "not found", "AbortError", "operation was aborted")
	o := jsonx.NewObject()
	switch {
	case timeout:
		o.Set("error", msg)
	case notFound:
		o.Set("error", `Command "`+acpCommand+`" not found. Please install it first.`)
	default:
		o.Set("error", "Failed to discover ACP models: "+msg)
	}
	if notFound {
		o.Set("details", "Run: "+acpsession.AcpInstallHint(acpCommand))
	} else {
		o.Set("details", "Make sure the ACP command is installed and accessible in your PATH")
	}
	return &early{500, o}
}

// discoveredModels reads the session: the "model" config option's choices
// (modern agents), else models.availableModels; the current model carries
// the session's thinking depths and Fast; Codex's catalog fills the
// others; none at all is one "default" model.
func (s *Service) discoveredModels(ctx context.Context, b []byte, acpCommand string, acpArgs any) ([]fetched, error) {
	v, err := jsonx.Parse(b)
	if err != nil {
		return nil, httpx.DeferBecause("acp session shape")
	}
	resp, ok := jsonx.AsObject(v)
	if !ok {
		return nil, httpx.DeferBecause("acp session shape")
	}
	// The depths and Fast are read from the config options alone (the
	// legacy models block may hold plain strings).
	var typed acpsession.SessionResponse
	if co := resp.Val("configOptions"); co != nil {
		if json.Unmarshal(jsonx.Marshal(co), &typed.ConfigOptions) != nil {
			return nil, httpx.DeferBecause("acp session shape")
		}
	}

	var modelOpt *jsonx.Object
	if opts, ok := resp.Val("configOptions").([]any); ok {
		for _, x := range opts {
			if o, ok := jsonx.AsObject(x); ok && o.Val("category") == "model" {
				modelOpt = o
				break
			}
		}
		if modelOpt == nil {
			for _, x := range opts {
				if o, ok := jsonx.AsObject(x); ok && o.Val("id") == "model" {
					modelOpt = o
					break
				}
			}
		}
	}
	var current any
	var fromOptions []any
	if modelOpt != nil {
		current = modelOpt.Val("currentValue")
		if ov := modelOpt.Val("options"); ov != nil {
			opts, ok := ov.([]any)
			if !ok {
				return nil, httpx.DeferBecause("acp model options shape")
			}
			// ACP select configOptions may hold flat options ({value, name}) or
			// grouped SessionConfigSelectGroup entries ({group, name, options})
			// such as DeepSeek Harness (dsh --profile acp) (X: @CNSA0422).
			nonEmptyGroups := 0
			for _, x := range opts {
				if o, ok := jsonx.AsObject(x); ok {
					if gopts, ok := o.Val("options").([]any); ok && len(gopts) > 0 {
						nonEmptyGroups++
					}
				}
			}
			appendOpt := func(o *jsonx.Object, groupName string) {
				val, ok := o.Val("value").(string)
				if !ok {
					return
				}
				m := jsonx.NewObject()
				m.Set("modelId", val)
				name, _ := o.Val("name").(string)
				if name != "" {
					if nonEmptyGroups > 1 && groupName != "" && !strings.Contains(name, groupName) {
						name = name + " (" + groupName + ")"
					}
					m.Set("name", name)
				} else if nonEmptyGroups > 1 && groupName != "" {
					m.Set("name", val+" ("+groupName+")")
				}
				if d, ok := o.Val("description").(string); ok {
					m.Set("description", d)
				}
				fromOptions = append(fromOptions, m)
			}
			for _, x := range opts {
				o, ok := jsonx.AsObject(x)
				if !ok {
					continue
				}
				if gopts, ok := o.Val("options").([]any); ok {
					groupName, _ := o.Val("name").(string)
					if groupName == "" {
						groupName, _ = o.Val("group").(string)
					}
					for _, gx := range gopts {
						if goObj, ok := jsonx.AsObject(gx); ok {
							appendOpt(goObj, groupName)
						}
					}
					continue
				}
				appendOpt(o, "")
			}
		}
	}
	available := fromOptions
	if len(available) == 0 {
		available = nil
		if mv, ok := jsonx.AsObject(resp.Val("models")); ok {
			if av := mv.Val("availableModels"); jsonx.Truthy(av) {
				arr, ok := av.([]any)
				if !ok {
					return nil, httpx.DeferBecause("acp available models shape")
				}
				available = arr
			}
		}
	}

	buildEffortCaps := func(values []string, fast, ultra bool) *jsonx.Object {
		o := jsonx.NewObject()
		if levels := acpsession.AlmaEffortLevels(values); len(levels) > 0 {
			o.Set("reasoning", true)
			o.Set("reasoningLevels", strs(levels))
			o.Set("acpEffortLevels", strs(values))
		}
		if fast {
			o.Set("acpFastMode", true)
		}
		if ultra {
			o.Set("acpUltrafast", true)
		}
		return o
	}
	effortCaps := buildEffortCaps(acpsession.EffortValues(&typed), acpsession.SupportsFast(&typed), acpsession.SupportsUltrafast(&typed))
	probedCaps, _ := jsonx.AsObject(resp.Val("_almaModelCaps"))

	type entry struct {
		id          string
		name        any
		description string
	}
	entries := make([]entry, 0, len(available))
	for i, x := range available {
		var e entry
		switch m := x.(type) {
		case string:
			e.id, e.name = m, m
			if strings.Contains(m, " ") || startsUpper(m) {
				e.id = acpModelID(m)
			}
		case *jsonx.Object:
			if mid := m.Val("modelId"); jsonx.Truthy(mid) {
				sid, ok := mid.(string)
				if !ok {
					return nil, httpx.DeferBecause("acp model id")
				}
				e.id, e.name = sid, firstTruthy(m.Val("name"), mid)
			} else {
				raw, ok := firstTruthy(m.Val("id"), m.Val("name"), "model-"+strconv.Itoa(i)).(string)
				if !ok {
					return nil, httpx.DeferBecause("acp model id")
				}
				e.id = raw
				if strings.Contains(raw, " ") || startsUpper(raw) {
					e.id = acpModelID(raw)
				}
				e.name = firstTruthy(m.Val("name"), m.Val("id"), "Model "+strconv.Itoa(i+1))
			}
			if d, ok := m.Val("description").(string); ok {
				e.description = d
			}
		default:
			return nil, httpx.DeferBecause("acp model shape")
		}
		entries = append(entries, e)
	}

	ops := make([]modelcaps.Op, len(entries))
	for i, e := range entries {
		name, _ := e.name.(string)
		ops[i] = modelcaps.Op{Fn: "acpCatalog", ModelID: e.id, Description: e.description, Name: name}
	}
	facts, err := s.caps(ctx, false, ops)
	if err != nil {
		return nil, err
	}
	list := make([]fetched, len(entries))
	for i, e := range entries {
		caps := facts[i].Clone()
		caps.Set("streaming", true)
		caps.Set("functionCalling", true)
		var modelEffort *jsonx.Object
		if probedCaps != nil {
			if pm, ok := jsonx.AsObject(probedCaps.Val(e.id)); ok && pm != nil {
				var vals []string
				if raw, ok := pm.Val("effortValues").([]any); ok {
					for _, x := range raw {
						if sv, ok := x.(string); ok {
							vals = append(vals, sv)
						}
					}
				}
				modelEffort = buildEffortCaps(vals, jsonx.Truthy(pm.Val("fast")), jsonx.Truthy(pm.Val("ultrafast")))
			}
		}
		if modelEffort != nil {
			for _, k := range modelEffort.Keys() {
				caps.Set(k, modelEffort.Val(k))
			}
		} else if current == e.id {
			for _, k := range effortCaps.Keys() {
				caps.Set(k, effortCaps.Val(k))
			}
		}
		list[i] = fetched{id: e.id, name: e.name, caps: caps, description: e.description, probedCaps: modelEffort != nil}
	}

	if isCodexAcpCommand(acpCommand, acpArgs) && s.CodexCatalogFile != nil {
		objs := make([]any, len(list))
		for i, f := range list {
			o := jsonx.NewObject()
			o.Set("id", f.id)
			o.Set("capabilities", f.caps)
			objs[i] = o
		}
		if next := withCodexCatalog(objs, readCodexCatalog(s.CodexCatalogFile())); next != nil {
			for i := range list {
				if o, ok := jsonx.AsObject(next[i]); ok {
					if c, ok := jsonx.AsObject(o.Val("capabilities")); ok {
						list[i].caps = c
					}
				}
			}
		}
	}

	if len(list) == 0 {
		caps := jsonx.NewObject()
		caps.Set("streaming", true)
		caps.Set("functionCalling", true)
		list = []fetched{{id: "default", name: "Default", caps: caps}}
	}
	return list, nil
}

func startsUpper(s string) bool { return s != "" && s[0] >= 'A' && s[0] <= 'Z' }

// acpModelID is normalizeModelId: a display name's first word, lower-cased
// ("Default (recommended)" is "default").
func acpModelID(display string) string {
	end := strings.IndexFunc(display, func(r rune) bool { return r == '(' || jsonx.IsJSSpace(r) })
	if end >= 0 {
		display = display[:end]
	}
	return jsLower(display)
}

// keepACPCaps keeps, on a fetched ACP model, the thinking depths and Fast
// an earlier turn recorded when this fetch could not see them (a session
// shows them for its current model only).
func keepACPCaps(caps *jsonx.Object, ex *jsonx.Object) *jsonx.Object {
	if ex == nil || caps == nil {
		return caps
	}
	exCaps, ok := jsonx.AsObject(ex.Val("capabilities"))
	if !ok {
		return caps
	}
	out := caps
	if jsonx.Truthy(exCaps.Val("acpEffortLevels")) && !jsonx.Truthy(caps.Val("acpEffortLevels")) {
		out = out.Clone()
		out.Set("reasoning", true)
		if v, ok := exCaps.Get("reasoningLevels"); ok {
			out.Set("reasoningLevels", v)
		} else {
			out.Delete("reasoningLevels")
		}
		out.Set("acpEffortLevels", exCaps.Val("acpEffortLevels"))
	}
	if jsonx.Truthy(exCaps.Val("acpFastMode")) && !jsonx.Truthy(caps.Val("acpFastMode")) {
		if out == caps {
			out = out.Clone()
		}
		out.Set("acpFastMode", true)
	}
	if v, ok := exCaps.Get("acpUltrafast"); ok && !caps.Has("acpUltrafast") {
		if out == caps {
			out = out.Clone()
		}
		out.Set("acpUltrafast", v)
	}
	return out
}
