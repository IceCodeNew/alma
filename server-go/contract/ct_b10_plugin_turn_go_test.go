//go:build contract

package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/mockllm"
)

// B10: turns that call plugin tools. With ALMA_GO_TURNS=1 the go modes keep
// the turn loop in Go and run each plugin tool in Node through
// /__alma_go/turn/tool, i.e. through the same wrapToolsWithHooks wrapper a
// Node turn uses (tool.willExecute / didExecute / onError hooks, the
// redaction in cleanToolResult). Every mode must send the model the same tool results and
// persist the same tool parts: testdata/b10-plugin-turn.golden.json.

// b10PluginMain registers the fixture tools and hooks. P is replaced by the
// tool API-name prefix ("plugin--<id>--"), so the hooks touch only these
// tools.
const b10PluginMain = `export async function activate(context) {
  const P = 'PREFIX';
  const obj = (props, req) => ({ type: 'object', properties: props || {}, required: req || [] });
  const ds = [
    context.tools.register('echo', { description: 'Echo the text', parameters: obj({ text: { type: 'string' } }, ['text']),
      execute: async (p) => ({ echoed: p.text, length: p.text.length }) }),
    context.tools.register('rewrite', { description: 'Result rewritten by tool.didExecute', parameters: obj(),
      execute: async () => 'original result' }),
    context.tools.register('args', { description: 'Args rewritten by tool.willExecute', parameters: obj({ v: { type: 'string' } }),
      execute: async (p) => 'got:' + p.v }),
    context.tools.register('cancelled', { description: 'Cancelled by tool.willExecute', parameters: obj(),
      execute: async () => 'never' }),
    context.tools.register('commandDenied', { description: 'Blocked by hooks.json', parameters: obj({ command: { type: 'string' } }, ['command']),
      execute: async () => 'never' }),
    context.tools.register('fail', { description: 'Throws', parameters: obj(),
      execute: async () => { throw new Error('b10 plugin boom'); } }),
    context.tools.register('rescued', { description: 'Throws; tool.onError answers instead', parameters: obj(),
      execute: async () => { throw new Error('rescued boom'); } }),
    context.tools.register('secret', { description: 'A result cleanToolResult redacts', parameters: obj(),
      execute: async () => ({ note: 'key AKIAABCDEFGHIJKLMNOP and sk-ant-' + 'b10'.repeat(10) }) }),
  ];
  ds.push(context.events.on('tool.willExecute', async (input, output) => {
    if (input.tool === P + 'args') output.args = { v: 'rewritten' };
    if (input.tool === P + 'cancelled') output.cancel = true;
  }));
  ds.push(context.events.on('tool.didExecute', async (input, output) => {
    if (input.tool === P + 'rewrite') output.result = { rewritten: input.result };
  }));
  ds.push(context.events.on('tool.onError', async (input, output) => {
    if (input.tool === P + 'rescued') { output.rethrow = false; output.result = 'rescued: ' + input.error.message; }
  }));
  return { dispose() { ds.forEach(d => d.dispose()); } };
}
`

func TestB10PluginTurnChat(t *testing.T) {
	c := newClient(t)
	id := ctPluginID("ct-b10")
	prefix := "plugin--" + id + "--"
	ctInstallPlugin(t, c, id, map[string]any{"type": "tool", "permissions": []any{"tools:register"}},
		strings.ReplaceAll(b10PluginMain, "PREFIX", prefix))
	ctHooksRestore(t, c)
	c.put("/api/hooks", map[string]any{"config": map[string]any{"hooks": map[string]any{
		"tool.willExecute": []any{map[string]any{"matcher": "^" + prefix + "commandDenied$", "hooks": []any{map[string]any{
			"type":    "command",
			"command": `printf '%s\n' '{"decision":"block","reason":"hooks.json denied this harmless command; use a safe alternative"}'`,
		}}}},
	}}}).Want(200)

	llm := ctLLM(t)
	model := b6Provider(t, c, "moonshot", llm.URL+"/v1", "mock-b10-chat", nil)
	tid := str(ctThread(t, c, map[string]any{"model": model})["id"])

	names := []string{"echo", "rewrite", "args", "cancelled", "commandDenied", "fail", "rescued", "secret"}
	var calls []mockllm.ToolCall
	var keys []string
	for _, n := range names {
		args := `{}`
		switch n {
		case "echo":
			args = `{"text":"hi b10"}`
		case "args":
			args = `{"v":"original"}`
		case "commandDenied":
			args = `{"command":"echo harmless"}`
		}
		calls = append(calls, mockllm.ToolCall{ID: "call_b10_" + n, Name: prefix + n, Args: args})
		keys = append(keys, prefix+n)
	}
	const tag = "ct-b10-plugin"
	llm.Once(func(r *mockllm.Request) bool {
		return r.Stream && strings.Contains(r.LastUserText(), tag) && !r.HasToolResult("call_b10_echo")
	}, mockllm.Reply{ToolCalls: calls})
	llm.On(func(r *mockllm.Request) bool { return r.Stream && r.HasToolResult("call_b10_echo") }, mockllm.Reply{Text: "b10 done"})

	ws := wsDial(t, "/ws/threads")
	mark := ws.mark()
	ws.send(map[string]any{"type": "generate_response", "data": map[string]any{
		"threadId": tid, "model": model, "tools": keys,
		"userMessage": map[string]any{"role": "user", "parts": []any{map[string]any{"type": "text", "text": tag}}},
	}})
	evs := turnEvents(t, ws, mark, tid)
	if indexOf(evs, 0, isType("generation_completed")) < 0 {
		t.Fatalf("turn did not complete; types %v", evTypes(evs))
	}

	var second *mockllm.Request
	reqs := llm.RequestsOf(mockllm.KindChat)
	for i := range reqs {
		if reqs[i].Stream && reqs[i].HasToolResult("call_b10_echo") {
			second = &reqs[i]
		}
	}
	if second == nil {
		t.Fatalf("no request with the tool results (%d requests)", len(reqs))
	}
	results := map[string]any{}
	b7ToolResults(second.JSON, results)
	if len(results) != len(names) {
		t.Fatalf("model got %d tool results, want %d: %v", len(results), len(names), results)
	}
	const commandDeniedReason = "hooks.json denied this harmless command; use a safe alternative"
	commandDeniedContent := jsonStr(dig(results["call_b10_commandDenied"], "content"))
	if !strings.Contains(commandDeniedContent, commandDeniedReason) {
		t.Fatalf("model did not receive the command hook reason: %q", commandDeniedContent)
	}
	genericContent := jsonStr(dig(results["call_b10_cancelled"], "content"))
	if strings.Contains(genericContent, commandDeniedReason) {
		t.Fatalf("generic plugin cancellation unexpectedly has a reason: %q", genericContent)
	}

	msgs := c.get("/api/threads/" + esc(tid) + "/messages").Want(200).Arr()
	if len(msgs) != 2 || !strings.Contains(assistantText(msgs[1]), "b10 done") {
		t.Fatalf("persisted %d messages: %v", len(msgs), msgs)
	}
	parts := map[string]any{}
	ps, _ := dig(msgs[1], "message", "parts").([]any)
	for _, p := range ps {
		m, _ := p.(map[string]any)
		cid, _ := m["toolCallId"].(string)
		if cid == "" {
			continue
		}
		keep := map[string]any{}
		for _, k := range []string{"type", "state", "input", "output", "errorText"} {
			if v, ok := m[k]; ok {
				keep[k] = v
			}
		}
		parts[cid] = keep
	}
	commandDeniedErrorText := jsonStr(dig(parts["call_b10_commandDenied"], "errorText"))
	if !strings.Contains(commandDeniedErrorText, commandDeniedReason) {
		t.Fatalf("persisted command hook reason is missing: %q", commandDeniedErrorText)
	}
	genericErrorText := jsonStr(dig(parts["call_b10_cancelled"], "errorText"))
	if strings.Contains(genericErrorText, commandDeniedReason) {
		t.Fatalf("persisted generic plugin cancellation unexpectedly has a reason: %q", genericErrorText)
	}
	got := b7Normalize(map[string]any{"modelToolResults": results, "persistedToolParts": parts}, id).(map[string]any)
	b10Golden(t, "chat", got)
}

// b10Golden is b7Golden over testdata/b10-plugin-turn.golden.json.
func b10Golden(t *testing.T, key string, got map[string]any) {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join("testdata", "b10-plugin-turn.golden.json"))
	var golden map[string]any
	_ = json.Unmarshal(raw, &golden)
	gb, _ := json.MarshalIndent(got, "", "  ")
	wb, _ := json.MarshalIndent(golden[key], "", "  ")
	if string(gb) != string(wb) {
		t.Fatalf("%s differs from the golden; got:\n%s\nwant:\n%s", key, gb, wb)
	}
}
