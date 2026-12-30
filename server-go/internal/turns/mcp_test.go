package turns

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/nodebridge"
)

// fakeMCP is an MCP manager with one server, "srv".
type fakeMCP struct {
	mu         sync.Mutex
	calls      []string // tool + " " + JSON args
	reads      []string
	workspaces []mcpclient.WorkspaceContext
	// result answers CallTool (a JSON text); err fails it; block waits for ctx.
	result string
	err    error
	block  bool
	view   *mcpclient.Snapshot
}

func (f *fakeMCP) CallTool(ctx context.Context, server, tool string, args any, hasArgs bool) (any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, server+"/"+tool+" "+jsonx.MarshalString(args))
	if workspace, ok := mcpclient.WorkspaceFromContext(ctx); ok {
		f.workspaces = append(f.workspaces, workspace)
	}
	res, err, block := f.result, f.err, f.block
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return jsonx.Parse([]byte(res))
}

func (f *fakeMCP) ReadResource(_ context.Context, server, uri string) (*jsonx.Object, error) {
	f.mu.Lock()
	f.reads = append(f.reads, server+" "+uri)
	f.mu.Unlock()
	if uri == "mem://missing" {
		return nil, &mcpclient.McpError{Code: -32002, Message: "Resource not found"}
	}
	o := jsonx.NewObject()
	o.Set("uri", uri)
	if uri == "mem://bin" {
		o.Set("mimeType", "image/png")
		o.Set("blob", "AAAABBBB")
		return o, nil
	}
	o.Set("text", "body of "+uri)
	return o, nil
}

func (f *fakeMCP) View() *mcpclient.Snapshot {
	if f.view != nil {
		return f.view
	}
	return &mcpclient.Snapshot{}
}

func mustObj(t *testing.T, s string) *jsonx.Object {
	t.Helper()
	v, err := jsonx.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*jsonx.Object)
}

func mcpView(t *testing.T) *mcpclient.Snapshot {
	return &mcpclient.Snapshot{Servers: []mcpclient.ServerState{
		{Name: "srv", Initialized: true,
			Tools: []*jsonx.Object{mustObj(t, `{"name":"echo","inputSchema":{"type":"object","properties":{"count":{"type":"integer"},"text":{"type":"string"}}}}`)},
			Resources: []*jsonx.Object{
				mustObj(t, `{"uri":"mem://a","name":"A","mimeType":"text/plain"}`),
				mustObj(t, `{"uri":"mem://b","name":"B \"quoted\"","description":"second"}`),
			}},
		{Name: "down", Initialized: false, Resources: []*jsonx.Object{mustObj(t, `{"uri":"mem://z","name":"Z"}`)}},
	}}
}

// mcpTurn runs a turn whose model calls toolName with args, then says done.
func mcpTurn(t *testing.T, b *fakeBridge, direct map[string]any, toolName, meta, args string) (*llm, nodebridge.TurnFinishRequest) {
	t.Helper()
	argsJSON, _ := json.Marshal(args)
	l := &llm{script: []func(http.ResponseWriter, http.Flusher){
		sse(chunk(`{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"`+toolName+`","arguments":`+string(argsJSON)+`}}]}`, ""),
			chunk(`{}`, "tool_calls")),
		sse(chunk(`{"role":"assistant","content":"done"}`, ""), chunk(`{}`, "stop")),
	}}
	_, fin := startTurn(t, l, b, &fakeThreads{}, func(p map[string]any) {
		var m any
		_ = json.Unmarshal([]byte(meta), &m)
		p["tools"] = []any{map[string]any{"name": toolName, "type": "function", "mcp": m, "inputSchema": map[string]any{
			"type": "object", "properties": map[string]any{"count": map[string]any{}, "text": map[string]any{"type": "string"}, "server_name": map[string]any{"type": "string"}, "uri": map[string]any{"type": "string"}}}}}
		if direct != nil {
			p["mcpDirect"] = direct
		}
	})
	if fin.Outcome == nil {
		t.Fatalf("finish = %+v", fin)
	}
	return l, fin
}

var defaultDirect = map[string]any{"timeoutMs": 300000, "longTimeoutMs": 14400000, "maxTimeoutMs": 1800000, "overflow": false}

func TestMCPDirectCall(t *testing.T) {
	b := newFakeBridge()
	h := &fakeMCP{result: `{"content":[{"type":"text","text":"hello from mcp"}]}`, view: mcpView(t)}
	b.mcp = h
	l, fin := mcpTurn(t, b, defaultDirect, "srv__echo", `{"server":"srv","tool":"echo","safetyMode":"compact"}`, `{"count":"60","text":"hi"}`)
	if len(b.tools) != 0 {
		t.Fatalf("an MCP call went to Node: %+v", b.tools)
	}
	// normalizeMCPToolArgs: "60" becomes the integer the server's schema asks for.
	if len(h.calls) != 1 || h.calls[0] != `srv/echo {"count":60,"text":"hi"}` {
		t.Fatalf("calls = %v", h.calls)
	}
	if !strings.Contains(l.bodies[1], "hello from mcp") {
		t.Fatalf("second request = %s", l.bodies[1])
	}
	if len(fin.Rearview) != 1 || fin.Rearview[0] != (nodebridge.RearviewVisit{Tool: "srv__echo", Mark: "\u2713"}) {
		t.Fatalf("rearview = %+v", fin.Rearview)
	}
}

func TestMCPDirectCallCarriesWorkspaceToHost(t *testing.T) {
	b := newFakeBridge()
	h := &fakeMCP{result: `{"content":[]}`, view: mcpView(t)}
	b.mcp = h
	root := t.TempDir()
	mcpTurnWithWorkspace(t, b, root)
	if len(h.workspaces) != 1 || h.workspaces[0].Path != root || h.workspaces[0].SessionID != "t1" || h.workspaces[0].HostID != "" {
		t.Fatalf("workspace context = %+v", h.workspaces)
	}
}

func mcpTurnWithWorkspace(t *testing.T, b *fakeBridge, root string) {
	t.Helper()
	argsJSON, _ := json.Marshal(`{}`)
	l := &llm{script: []func(http.ResponseWriter, http.Flusher){
		sse(chunk(`{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"srv__echo","arguments":`+string(argsJSON)+`}}]}`, ""), chunk(`{}`, "tool_calls")),
		sse(chunk(`{"role":"assistant","content":"done"}`, ""), chunk(`{}`, "stop")),
	}}
	_, _ = startTurn(t, l, b, &fakeThreads{}, func(p map[string]any) {
		p["tools"] = []any{map[string]any{"name": "srv__echo", "type": "function", "mcp": map[string]any{"server": "srv", "tool": "echo"}, "inputSchema": map[string]any{"type": "object"}}}
		p["mcpDirect"] = defaultDirect
		p["workspacePath"] = root
	})
}

func TestMCPWithoutDirectGoesToNode(t *testing.T) {
	b := newFakeBridge()
	h := &fakeMCP{result: `{"content":[]}`}
	b.mcp = h
	mcpTurn(t, b, nil, "srv__echo", `{"server":"srv","tool":"echo"}`, `{}`)
	if len(b.tools) != 1 || len(h.calls) != 0 {
		t.Fatalf("tools = %+v, mcp calls = %v", b.tools, h.calls)
	}
}

func TestMCPDirectError(t *testing.T) {
	b := newFakeBridge()
	b.mcp = &fakeMCP{err: &mcpclient.McpError{Code: -32602, Message: "bad args"}}
	l, fin := mcpTurn(t, b, defaultDirect, "srv__echo", `{"server":"srv","tool":"echo","safetyMode":"compact"}`, `{}`)
	if !strings.Contains(l.bodies[1], "MCP error -32602: bad args") {
		t.Fatalf("second request = %s", l.bodies[1])
	}
	// The execute returned the error object: the wrapper saw a result.
	if len(fin.Rearview) != 1 || fin.Rearview[0].Mark != "\u2713" {
		t.Fatalf("rearview = %+v", fin.Rearview)
	}
}

func TestMCPDirectTimeout(t *testing.T) {
	b := newFakeBridge()
	b.mcp = &fakeMCP{block: true}
	direct := map[string]any{"timeoutMs": 50, "longTimeoutMs": 50, "maxTimeoutMs": 50, "overflow": false}
	l, fin := mcpTurn(t, b, direct, "srv__echo", `{"server":"srv","tool":"echo","safetyMode":"compact"}`, `{}`)
	// toModelOutput: a string output is JSON text.
	want := `\"Error: tool 'srv__echo' timed out after 0s and was terminated.`
	if !strings.Contains(l.bodies[1], want) {
		t.Fatalf("second request = %s", l.bodies[1])
	}
	if len(fin.Rearview) != 1 || fin.Rearview[0].Mark != "!" {
		t.Fatalf("rearview = %+v", fin.Rearview)
	}
}

func TestMCPDirectSecretGoesToNode(t *testing.T) {
	t.Setenv("ALMA_NODE_SECRET_REDACT", "1") // G256's kill switch: Go masks it otherwise
	b := newFakeBridge()
	b.mcp = &fakeMCP{result: `{"content":[{"type":"text","text":"key ghp_abcdefghijklmnop1234"}]}`}
	b.toolResultOut = &nodebridge.TurnToolResponse{Output: json.RawMessage(`{"content":[{"type":"text","text":"key ghp_…[redacted]"}]}`),
		ModelOutput: json.RawMessage(`{"type":"content","value":[{"type":"text","text":"node cleaned it"}]}`)}
	l, _ := mcpTurn(t, b, defaultDirect, "srv__echo", `{"server":"srv","tool":"echo","safetyMode":"compact"}`, `{}`)
	if len(b.toolResults) != 1 || !strings.Contains(string(b.toolResults[0].Result), "ghp_abcdefghijklmnop1234") || b.toolResults[0].ToolCallID != "call_1" {
		t.Fatalf("tool-result calls = %+v", b.toolResults)
	}
	if len(b.toolResults[0].Rearview) != 1 {
		t.Fatalf("the visit must ride on the tool-result call: %+v", b.toolResults[0])
	}
	if !strings.Contains(l.bodies[1], "node cleaned it") || strings.Contains(l.bodies[1], "ghp_abcdefghijklmnop1234") {
		t.Fatalf("second request = %s", l.bodies[1])
	}
}

func TestMCPDirectVisionBlock(t *testing.T) {
	b := newFakeBridge()
	h := &fakeMCP{result: `{"content":[]}`}
	b.mcp = h
	l, fin := mcpTurn(t, b, defaultDirect, "pw__browser_take_Screenshot", `{"server":"pw","tool":"browser_take_Screenshot","safetyMode":"passthrough"}`, `{}`)
	if len(h.calls) != 0 || !strings.Contains(l.bodies[1], "is not confirmed to support image input") || fin.Rearview[0].Mark != "!" {
		t.Fatalf("calls %v body %s rearview %+v", h.calls, l.bodies[1], fin.Rearview)
	}
}

func TestMCPResourceTools(t *testing.T) {
	b := newFakeBridge()
	h := &fakeMCP{view: mcpView(t)}
	b.mcp = h
	l, _ := mcpTurn(t, b, defaultDirect, "mcp_read_resource", `{"resource":"read","safetyMode":"exact"}`, `{"server_name":"srv","uri":"mem://a"}`)
	if len(h.reads) != 1 || h.reads[0] != "srv mem://a" || !strings.Contains(l.bodies[1], "body of mem://a") {
		t.Fatalf("reads %v body %s", h.reads, l.bodies[1])
	}

	ctx := context.Background()
	tr := &turn{}
	read := func(uri string) any {
		in := jsjson.Obj("server_name", "srv", "uri", uri)
		v, _ := tr.callMCPResource(ctx, h, "read", in)
		return v
	}
	if got := read("mem://bin"); got != "[Binary content: image/png, 8 bytes base64 encoded]" {
		t.Fatalf("binary = %v", got)
	}
	if got := read("mem://missing"); got != "Error reading resource: MCP error -32002: Resource not found" {
		t.Fatalf("missing = %v", got)
	}
	list := func(server string) any {
		in := jsjson.NewObject()
		if server != "" {
			in.Set("server_name", server)
		}
		v, _ := tr.callMCPResource(ctx, h, "list", in)
		return v
	}
	wantAll := "[\n  {\n    \"server\": \"srv\",\n    \"uri\": \"mem://a\",\n    \"name\": \"A\",\n    \"mimeType\": \"text/plain\"\n  },\n  {\n    \"server\": \"srv\",\n    \"uri\": \"mem://b\",\n    \"name\": \"B \\\"quoted\\\"\",\n    \"description\": \"second\"\n  }\n]"
	if got := list(""); got != wantAll {
		t.Fatalf("list all = %q", got)
	}
	// A named server is listed even when it is not initialized.
	if got := list("down"); got != "[\n  {\n    \"uri\": \"mem://z\",\n    \"name\": \"Z\"\n  }\n]" {
		t.Fatalf("list down = %q", got)
	}
	if got := list("nope"); got != "No resources found for server: nope" {
		t.Fatalf("list nope = %q", got)
	}
	if got := listMCPResources(&mcpclient.Snapshot{}, ""); got != "No resources available from any MCP server." {
		t.Fatalf("list empty = %q", got)
	}
}

func decodeJS(t *testing.T, s string) any {
	t.Helper()
	v, err := jsjson.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMCPModelOutput(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"__mcp_error":true,"message":"boom"}`, `{"type":"error-text","value":"boom"}`},
		{`{"__mcp_error":true,"message":""}`, `{"type":"error-text","value":"MCP tool error"}`},
		{`"Error: tool timed out"`, `{"type":"text","value":"\"Error: tool timed out\""}`},
		{`{"content":[],"isError":false}`, `{"type":"text","value":"{\"content\":[],\"isError\":false}"}`},
		{`{"content":[1,null]}`, `{"type":"text","value":"{\"content\":[1,null]}"}`},
		{`{"content":[{"type":"text","text":"a"},{"type":"image","data":"QUJD","mimeType":"image/png"},{"type":"audio","data":"QUJD"},` +
			`{"type":"resource","resource":{"uri":"file:///x","text":"body"}},{"type":"resource","resource":{"text":"bare"}},` +
			`{"type":"resource","resource":{"uri":"file:///b","blob":"QUJD","mimeType":"application/pdf"}},{"type":"resource","resource":{"uri":"file:///u"}},` +
			`{"type":"resource_link","uri":"file:///l","name":"l"},{"type":"weird","x":1}]}`,
			`{"type":"content","value":[{"type":"text","text":"a"},{"type":"file","data":{"type":"data","data":"QUJD"},"mediaType":"image/png"},` +
				`{"type":"text","text":"[file:///x]\nbody"},{"type":"text","text":"bare"},` +
				`{"type":"file","data":{"type":"data","data":"QUJD"},"mediaType":"application/pdf","filename":"file:///b"},{"type":"text","text":"[resource: file:///u]"},` +
				`{"type":"text","text":"[resource: file:///l]"},{"type":"text","text":"{\"type\":\"weird\",\"x\":1}"}]}`},
	}
	for _, c := range cases {
		mo := mcpModelOutput(decodeJS(t, c.in))
		b, _ := json.Marshal(mo)
		got, _ := jsjson.Normalize(b)
		want, _ := jsjson.Normalize([]byte(c.want))
		if string(got) != string(want) {
			t.Errorf("%s:\n got %s\nwant %s", c.in, got, want)
		}
	}
}

func TestCleanerCompactsMCPText(t *testing.T) {
	text := strings.Repeat("a", 5000)
	c := &resultCleaner{tool: "srv__echo"}
	out := c.clean(decodeJS(t, `{"content":[{"type":"text","text":"`+text+`"}]}`), "compact")
	marker := "\n...[alma compacted 4400 chars — INCOMPLETE MODEL-VISIBLE OUTPUT; no complete-read claim]...\n"
	ml := utf16Len(marker)
	head := int(float64(600-ml) * 0.65)
	tail := 600 - ml - head
	want := strings.Repeat("a", head) + marker + strings.Repeat("a", tail)
	got := jsjson.MarshalString(out)
	if c.fallback || got != jsjson.MarshalString(decodeJS(t, `{"content":[{"type":"text","text":`+jsjson.MarshalString(want)+`}]}`)) {
		t.Fatalf("fallback=%v got %s", c.fallback, got)
	}
	// Binary blocks keep their payload; exact mode only redacts.
	img := `{"content":[{"type":"image","data":"` + strings.Repeat("A", 4000) + `","mimeType":"image/png"}]}`
	c = &resultCleaner{tool: "srv__echo"}
	if got := jsjson.MarshalString(c.clean(decodeJS(t, img), "compact")); got != img || c.fallback {
		t.Fatalf("image block changed (fallback=%v)", c.fallback)
	}
	c = &resultCleaner{tool: "srv__echo"}
	long := `{"content":[{"type":"text","text":"` + text + `"}]}`
	if got := jsjson.MarshalString(c.clean(decodeJS(t, long), "exact")); got != long {
		t.Fatal("exact mode compacted")
	}
}

func TestCleanerScalesDownAndSpills(t *testing.T) {
	dir := t.TempDir()
	// Many fields: the first pass is over maxSerializedChars, so it scales.
	// The scaled budget is shorter than the marker, which still stays whole:
	// it ends in the spill path (Discord: Wakkana).
	var items []string
	for i := 0; i < 8; i++ {
		items = append(items, `{"type":"text","text":"`+strings.Repeat(string(rune('a'+i)), 2500)+`"}`)
	}
	c := &resultCleaner{tool: "srv__echo", dir: dir, spill: true}
	out := c.clean(decodeJS(t, `{"content":[`+strings.Join(items, ",")+`]}`), "compact")
	if c.fallback {
		t.Fatal("unexpected fallback")
	}
	s := jsjson.MarshalString(out)
	// The path is compared as it appears in JSON (Windows backslashes are escaped).
	esc := jsjson.MarshalString(dir)
	esc = esc[1 : len(esc)-1]
	if !strings.Contains(s, "Full output (1 lines, 2500 bytes) saved to "+esc[:min(len(esc), 20)]) {
		t.Fatalf("no spill pointer: %.400s", s)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 8 {
		t.Fatalf("spilled %d files", len(files))
	}
	for _, f := range files {
		full := jsjson.MarshalString(filepath.Join(dir, f.Name()) + ". For full coverage")
		if !strings.Contains(s, full[1:len(full)-1]) {
			t.Fatalf("marker lost the path of %s: %.600s", f.Name(), s)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if len(data) != 2500 || !strings.HasSuffix(files[0].Name(), ".txt") {
		t.Fatalf("spill %s has %d bytes", files[0].Name(), len(data))
	}
	// No overflow dir: Node spills.
	c = &resultCleaner{tool: "srv__echo", spill: true}
	c.clean(decodeJS(t, `{"content":[`+items[0]+`]}`), "compact")
	if !c.fallback {
		t.Fatal("want fallback without an overflow dir")
	}
}

func TestCleanerStreamReceipts(t *testing.T) {
	c := &resultCleaner{tool: "srv__sh"}
	out := c.clean(decodeJS(t, `{"stdout":"`+strings.Repeat("x\\n", 300)+`","stdoutComplete":true,"stdoutTruncated":false,"stderr":"a\r\nb","stderrComplete":true}`), "compact").(*jsjson.Object)
	if v, _ := out.Get("stdoutComplete"); v != false {
		t.Fatalf("stdoutComplete = %v", v)
	}
	if v, _ := out.Get("stdoutTruncated"); v != true {
		t.Fatalf("stdoutTruncated = %v", v)
	}
	// Normalizing newlines alone is not a cut.
	if v, _ := out.Get("stderrComplete"); v != true {
		t.Fatalf("stderrComplete = %v", v)
	}
	if v, _ := out.Get("stderr"); v != "a\nb" {
		t.Fatalf("stderr = %q", v)
	}
}

func TestCleanerSurrogateFallback(t *testing.T) {
	c := &resultCleaner{}
	u := utf16.Encode([]rune("😀x"))
	if s := c.u16slice(u, 0, 3); s != "😀x" || c.fallback {
		t.Fatal("whole pair")
	}
	c.u16slice(u, 1, 3)
	if !c.fallback {
		t.Fatal("a cut through a pair must fall back")
	}
}

func TestContainsSecret(t *testing.T) {
	cases := map[string]bool{
		"plain text":                          false,
		"key ghp_abcdefghijklmnop1234":        true,
		`"api_key": "abcd1234efgh5678ijkl"`:   true,
		"token = process.env.FOO_TOKEN_VALUE": false,
		"password: YOUR_PASSWORD_HERE_PLEASE": false,
		"secret=your-secret-123456789012":     false,
		"x" + strings.Repeat("A", 250) + "BSAabcdefghijklmnopqrstuvwx" + strings.Repeat("B", 10): false, // inside a base64 run
		"see BSAabcdefghijklmnopqrstuvwx":                      true,
		"TOKEN\u00a0=\u00a0abcdefgh12345678xyz":                true, // JS \s includes NBSP
		"to\u212aen=abcdefgh12345678xyz":                       true, // Kelvin sign: Node decides
		"AKIAABCDEFGHIJKLMNOP":                                 true,
		"eyJhbGciOiJIUzI1.eyJzdWIiOiIxMjM0.SflKxwRJSMeKKF2QT4": true,
	}
	for in, want := range cases {
		if got := containsSecret(in); got != want {
			t.Errorf("containsSecret(%q) = %v, want %v", in, got, want)
		}
	}
	// Image payload fields are not scanned.
	c := &resultCleaner{}
	c.checkSecrets(decodeJS(t, `{"type":"image","data":"ghp_abcdefghijklmnop1234"}`))
	if c.fallback {
		t.Fatal("scanned an image payload")
	}
}

func TestToolTimeouts(t *testing.T) {
	md := &nodebridge.TurnMCPDirect{TimeoutMs: 300000, LongTimeoutMs: 14400000, MaxTimeoutMs: 1800000}
	in := func(s string) any { return decodeJS(t, s) }
	cases := []struct {
		name, input string
		want        float64
	}{
		{"srv__echo", `{}`, 300000},
		{"srv__run_subAgent", `{}`, 14400000},
		{"srv__echo", `{"run_in_background":true}`, 14400000},
		{"srv__echo", `{"timeout":60000}`, 75000},
		{"srv__echo", `{"timeout":9999999}`, 1800000},
		// Seconds are not taken for milliseconds; 1800 may be either.
		{"srv__echo", `{"timeout":60}`, 75000},
		{"srv__echo", `{"timeout":999}`, 1014000},
		{"srv__echo", `{"timeout":1800}`, 300000},
		{"Bash", `{"command":"x","timeout_ms":60000}`, 75000},
		{"srv__echo", `{"timeout":"60000"}`, 300000},
		// run_script's own timeout is timeout_ms.
		{"run_script", `{"code":"x","timeout_ms":600000}`, 615000},
		{"run_script", `{"code":"x"}`, 300000},
	}
	for _, c := range cases {
		if got := resolveToolTimeoutMs(c.name, in(c.input), md); got != c.want {
			t.Errorf("%s %s = %v, want %v", c.name, c.input, got, c.want)
		}
	}
	for ms, want := range map[float64]string{300000: "5m", 315000: "5.3m", 14400000: "240m", 45000: "45s", 50: "0s", 500: "1s"} {
		if got := formatToolDuration(ms); got != want {
			t.Errorf("formatToolDuration(%v) = %q, want %q", ms, got, want)
		}
	}
}

func TestMCPDirectAbort(t *testing.T) {
	b := newFakeBridge()
	h := &fakeMCP{block: true}
	b.mcp = h
	tr := &turn{r: &Runner{Bridge: b, MCP: func() MCPHost { return h }}, p: &nodebridge.TurnPrepareResponse{TurnID: "turn1", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 60000, LongTimeoutMs: 60000, MaxTimeoutMs: 60000}},
		modelOutputs: map[string]*provider.ToolResultOutput{}}
	ctx, cancel := context.WithCancel(context.Background())
	tr.ctx, tr.cancel = ctx, cancel
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	def := nodebridge.TurnTool{Name: "srv__echo", MCP: &nodebridge.TurnMCPTool{Server: "srv", Tool: "echo"}}
	_, handled, err := tr.execMCP(def, jsjson.NewObject(), ai.ToolExecutionOptions{ToolCallID: "call_1"})
	if !handled || err == nil || err.Error() != "Generation stopped" {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
}

// An output cut below the old 2,000-char spill floor keeps its original too
// (Discord: kenton: a 1,500-char result trimmed to its limit kept no copy).
func TestCleanerSpillsSmallCuts(t *testing.T) {
	dir := t.TempDir()
	c := &resultCleaner{tool: "srv__echo", dir: dir, spill: true}
	out := c.clean(decodeJS(t, `{"content":[{"type":"text","text":"`+strings.Repeat("k", 1500)+`"}]}`), "compact")
	if c.fallback {
		t.Fatal("unexpected fallback")
	}
	if s := jsjson.MarshalString(out); !strings.Contains(s, "Full output (1 lines, 1500 bytes) saved to") {
		t.Fatalf("no spill pointer: %.400s", s)
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Fatalf("spilled %d files", len(files))
	}
}

func TestCleanerDropsEchoedStructuredContent(t *testing.T) {
	c := &resultCleaner{tool: "srv__echo"}
	echo := `{"content":[{"type":"text","text":"{\"b\":[1,2],\"a\":\"x\"}"}],"structuredContent":{"a":"x","b":[1,2]}}`
	if got := jsjson.MarshalString(c.clean(decodeJS(t, echo), "compact")); got != `{"content":[{"type":"text","text":"{\"b\":[1,2],\"a\":\"x\"}"}]}` {
		t.Fatalf("echo kept: %s", got)
	}
	// A prose summary is not the same value: both stay.
	prose := `{"content":[{"type":"text","text":"2 results"}],"structuredContent":{"a":"x"}}`
	if got := jsjson.MarshalString(c.clean(decodeJS(t, prose), "compact")); got != prose {
		t.Fatalf("prose result changed: %s", got)
	}
}
