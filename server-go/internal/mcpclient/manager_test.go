package mcpclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// The test binary doubles as a tiny stdio MCP server: MCP_TEST_SERVER=ok
// serves tools/resources, =crash writes to stderr and exits, =hub is a slow,
// paged tools hub (list_timeout_test.go).
func TestMain(m *testing.M) {
	switch os.Getenv("MCP_TEST_SERVER") {
	case "ok":
		serveTestMCP()
		os.Exit(0)
	case "hub":
		serveHubMCP()
		os.Exit(0)
	case "crash":
		fmt.Fprintln(os.Stderr, "boom: missing API key")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func serveTestMCP() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	var mu sync.Mutex
	var advertised bool
	var whereID any
	send := func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		os.Stdout.Write(append(b, '\n'))
		mu.Unlock()
	}
	reply := func(id any, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	for in.Scan() {
		var msg struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil || msg.ID == nil {
			continue
		}
		if msg.ID == float64(9001) {
			cwd, _ := os.Getwd()
			b, _ := json.Marshal(map[string]any{"cwd": cwd, "pid": os.Getpid(), "roots": msg.Result, "rootsAdvertised": advertised})
			reply(whereID, map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}})
			continue
		}
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			URI       string         `json:"uri"`
			Caps      map[string]any `json:"capabilities"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		switch msg.Method {
		case "initialize":
			advertised = p.Caps["roots"] != nil
			reply(msg.ID, map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{"subscribe": true, "listChanged": true}},
				"serverInfo":      map[string]any{"name": "test", "version": "1"},
			})
		case "tools/list":
			reply(msg.ID, map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "Echo it [alma-output-safety: exact]", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}}},
				map[string]any{"name": "typed", "inputSchema": map[string]any{"type": "object"}, "outputSchema": map[string]any{"type": "object"}},
				map[string]any{"name": "touch", "inputSchema": map[string]any{"type": "object"}},
			}})
		case "tools/call":
			switch p.Name {
			case "touch":
				reply(msg.ID, map[string]any{"content": []any{}})
				send(map[string]any{"jsonrpc": "2.0", "method": "notifications/resources/list_changed"})
			case "where":
				whereID = msg.ID
				send(map[string]any{"jsonrpc": "2.0", "id": 9001, "method": "roots/list", "params": map[string]any{}})
			default:
				reply(msg.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": fmt.Sprint(p.Arguments["text"])}}})
			}
		case "resources/list":
			reply(msg.ID, map[string]any{"resources": []any{map[string]any{"uri": "test://hello", "name": "hello", "mimeType": "text/plain", "size": 5}}})
		case "resources/templates/list":
			reply(msg.ID, map[string]any{"resourceTemplates": []any{map[string]any{"uriTemplate": "test://doc/{name}", "name": "doc"}}})
		case "resources/read":
			if p.URI != "test://hello" {
				reply(msg.ID, map[string]any{"contents": []any{}})
				continue
			}
			reply(msg.ID, map[string]any{"contents": []any{map[string]any{"uri": p.URI, "mimeType": "text/plain", "text": "hello"}}})
		case "resources/subscribe":
			reply(msg.ID, map[string]any{})
			send(map[string]any{"jsonrpc": "2.0", "method": "notifications/resources/updated", "params": map[string]any{"uri": p.URI}})
		case "resources/unsubscribe":
			reply(msg.ID, map[string]any{})
		default:
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
		}
	}
}

type event struct {
	typ  string
	data string
}

func newTestManager(t *testing.T, servers string) (*Manager, chan event, *[]int64) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exeJSON, _ := json.Marshal(exe)
	path := filepath.Join(t.TempDir(), "mcp.json")
	cfg := strings.ReplaceAll(servers, "$EXE", string(exeJSON))
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	events := make(chan event, 16)
	var seqs []int64
	var mu sync.Mutex
	m := &Manager{
		ConfigPath: path,
		Publish: func(_ context.Context, s *jsonx.Object) error {
			mu.Lock()
			seqs = append(seqs, s.Val("seq").(int64))
			mu.Unlock()
			return nil
		},
		Emit: func(_ context.Context, typ string, d *jsonx.Object) error {
			events <- event{typ, jsonx.MarshalString(d)}
			return nil
		},
	}
	t.Cleanup(m.StopAll)
	return m, events, &seqs
}

const testConfig = `{"mcpServers": {
  "Good Server": {"command": $EXE, "env": {"MCP_TEST_SERVER": "ok"}},
  "broken": {"command": "/nonexistent/mcp-test-bin"},
  "crash": {"command": $EXE, "env": {"MCP_TEST_SERVER": "crash"}},
  "neither": {"foo": 1},
  "empty": {"command": ""}
}}`

func TestManagerStdio(t *testing.T) {
	m, events, seqs := newTestManager(t, testConfig)
	ctx := context.Background()
	m.Initialize(ctx)

	got := jsonx.MarshalString(m.View().Status())
	for _, want := range []string{
		`{"name":"Good Server","initialized":true,"toolCount":3,"resourceCount":1}`,
		`{"name":"broken","initialized":false,"toolCount":0,"resourceCount":0,"lastError":"spawn /nonexistent/mcp-test-bin ENOENT"}`,
		`{"name":"empty","initialized":false,"toolCount":0,"resourceCount":0,"lastError":"The argument 'file' cannot be empty. Received ''"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("status lacks %s\n%s", want, got)
		}
	}
	if strings.Contains(got, `"neither"`) {
		t.Errorf("a config with neither command nor url is listed: %s", got)
	}
	var crash ServerState
	for _, s := range m.View().Servers {
		if s.Name == "crash" {
			crash = s
		}
	}
	if crash.LastError == nil || !strings.HasPrefix(*crash.LastError, "boom: missing API key\n\n") || !strings.HasSuffix(*crash.LastError, "Connection closed") {
		t.Errorf("crash lastError = %v", crash.LastError)
	}

	// Stored shapes: size stripped, description kept raw.
	var good ServerState
	for _, s := range m.View().Servers {
		if s.Name == "Good Server" {
			good = s
		}
	}
	if g := jsonx.MarshalString(good.Resources[0]); g != `{"uri":"test://hello","name":"hello","mimeType":"text/plain"}` {
		t.Errorf("resource = %s", g)
	}
	if d := toolDescription(good.Tools[0], "Good Server"); d != "Echo it" {
		t.Errorf("description = %q", d)
	}
	if d := toolDescription(good.Tools[1], "Good Server"); d != "Tool from MCP server: Good Server" {
		t.Errorf("fallback description = %q", d)
	}
	if id := ToolID("Good Server", "echo"); id != "good-server__echo" {
		t.Errorf("ToolID = %q", id)
	}

	// callTool.
	args := jsonx.NewObject()
	args.Set("text", "hi")
	res, err := m.CallTool(ctx, "Good Server", "echo", args, true)
	if err != nil || jsonx.MarshalString(res) != `{"content":[{"text":"hi","type":"text"}]}` {
		t.Errorf("CallTool = %v, %v", jsonx.MarshalString(res), err)
	}
	if _, err := m.CallTool(ctx, "Good Server", "typed", nil, false); err == nil || err.Error() != "MCP error -32600: Tool typed has an output schema but did not return structured content" {
		t.Errorf("typed CallTool err = %v", err)
	}
	if _, err := m.CallTool(ctx, "broken", "echo", nil, false); err == nil || err.Error() != "MCP server not available: broken" {
		t.Errorf("broken CallTool err = %v", err)
	}

	// Resources.
	c, err := m.ReadResource(ctx, "Good Server", "test://hello")
	if err != nil || jsonx.MarshalString(c) != `{"uri":"test://hello","mimeType":"text/plain","text":"hello"}` {
		t.Errorf("ReadResource = %v, %v", jsonx.MarshalString(c), err)
	}
	if _, err := m.ReadResource(ctx, "Good Server", "test://nope"); err == nil || err.Error() != "Resource not found: test://nope" {
		t.Errorf("ReadResource missing err = %v", err)
	}
	if err := m.Subscribe(ctx, "Good Server", "test://hello"); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, events, event{"resource_updated", `{"serverName":"Good Server","uri":"test://hello"}`})
	m.Unsubscribe(ctx, "Good Server", "test://hello")
	if _, err := m.CallTool(ctx, "Good Server", "touch", nil, false); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, events, event{"resources_changed", `{"serverName":"Good Server"}`})

	// Reconnect.
	if ok, msg := m.Reconnect(ctx, "nope"); ok || msg != `Server "nope" not found in config` {
		t.Errorf("Reconnect(nope) = %v %q", ok, msg)
	}
	if ok, msg := m.Reconnect(ctx, "broken"); ok || msg != "spawn /nonexistent/mcp-test-bin ENOENT" {
		t.Errorf("Reconnect(broken) = %v %q", ok, msg)
	}
	if ok, msg := m.Reconnect(ctx, "Good Server"); !ok {
		t.Errorf("Reconnect(Good Server) = %v %q", ok, msg)
	}
	// stop + start moves the server to the end of the map, as in Node.
	st := m.View().Servers
	if st[len(st)-1].Name != "Good Server" || !st[len(st)-1].Initialized {
		t.Errorf("after reconnect: %+v", st[len(st)-1])
	}

	// Refreshes that overlap share one run.
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = m.Refresh(ctx) }()
	}
	wg.Wait()
	if n := len(m.View().Servers); n != 4 {
		t.Errorf("after refresh: %d servers", n)
	}
	for i := 1; i < len(*seqs); i++ {
		if (*seqs)[i] <= (*seqs)[i-1] {
			t.Fatalf("publish seq not increasing: %v", *seqs)
		}
	}
	if m.View().Seq != (*seqs)[len(*seqs)-1] {
		t.Errorf("view seq %d, last published %d", m.View().Seq, (*seqs)[len(*seqs)-1])
	}
}

func wantEvent(t *testing.T, ch chan event, want event) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Errorf("event = %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("no %s event", want.typ)
	}
}

func TestStopAllEndsChild(t *testing.T) {
	m, _, _ := newTestManager(t, `{"mcpServers": {"a": {"command": $EXE, "env": {"MCP_TEST_SERVER": "ok"}}}}`)
	m.Initialize(context.Background())
	sv := m.get("a")
	if sv == nil || !sv.initialized {
		t.Fatal("not initialized")
	}
	st := sv.conn.t.(*stdioTransport)
	m.StopAll()
	select {
	case <-st.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("child still running after StopAll")
	}
	if len(m.View().Servers) != 0 {
		t.Errorf("servers after StopAll: %d", len(m.View().Servers))
	}
}

func TestIndentMatchesJSONStringify(t *testing.T) {
	src := `{"mcpServers":{"b":{"command":"npx","args":["-y","x"],"env":{}},"1":{"url":"https://e.com/mcp","headers":{"A":" "}}},"n":1e21,"e":[]}`
	v, err := jsonx.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"mcpServers\": {\n    \"1\": {\n      \"url\": \"https://e.com/mcp\",\n      \"headers\": {\n        \"A\": \" \"\n      }\n    },\n    \"b\": {\n      \"command\": \"npx\",\n      \"args\": [\n        \"-y\",\n        \"x\"\n      ],\n      \"env\": {}\n    }\n  },\n  \"n\": 1e+21,\n  \"e\": []\n}"
	if got := string(Indent(v)); got != want {
		t.Errorf("Indent:\n%s\nwant:\n%s", got, want)
	}
}
