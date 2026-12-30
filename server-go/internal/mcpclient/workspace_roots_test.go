package mcpclient

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

func serveWorkspaceMCP() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	var mu sync.Mutex
	var roots any = []any{}
	var rootsAdvertised bool
	rootsReady := make(chan struct{})
	var rootsOnce sync.Once
	send := func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		mu.Unlock()
	}
	reply := func(id any, result any) { send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) }
	for in.Scan() {
		var msg struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			var p struct {
				Capabilities struct {
					Roots any `json:"roots"`
				} `json:"capabilities"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			rootsAdvertised = p.Capabilities.Roots != nil
			reply(msg.ID, map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "workspace-test", "version": "1"},
			})
		case "notifications/initialized":
			send(map[string]any{"jsonrpc": "2.0", "id": 9001, "method": "roots/list", "params": map[string]any{}})
		case "roots/list":
			// This branch is intentionally unused: roots/list is a server request,
			// not a client request. Keep the fake protocol server strict.
		case "tools/list":
			reply(msg.ID, map[string]any{"tools": []any{
				map[string]any{"name": "where", "inputSchema": map[string]any{"type": "object"}},
			}})
		case "tools/call":
			id := msg.ID
			go func() {
				<-rootsReady
				cwd, _ := os.Getwd()
				payload, _ := json.Marshal(map[string]any{"cwd": cwd, "pid": os.Getpid(), "roots": roots, "rootsAdvertised": rootsAdvertised})
				reply(id, map[string]any{"content": []any{map[string]any{"type": "text", "text": string(payload)}}})
			}()
		default:
			if msg.ID == float64(9001) && len(msg.Result) > 0 {
				var result struct {
					Roots any `json:"roots"`
				}
				if json.Unmarshal(msg.Result, &result) == nil && result.Roots != nil {
					roots = result.Roots
				}
				rootsOnce.Do(func() { close(rootsReady) })
			}
		}
	}
}

func workspaceToolResult(t *testing.T, result any) *jsonx.Object {
	t.Helper()
	outer, ok := jsonx.AsObject(result)
	if !ok {
		t.Fatalf("MCP result is not an object: %s", jsonx.MarshalString(result))
	}
	content, ok := outer.Val("content").([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("MCP content = %s", jsonx.MarshalString(outer.Val("content")))
	}
	block, ok := jsonx.AsObject(content[0])
	if !ok {
		t.Fatalf("MCP content block = %s", jsonx.MarshalString(content[0]))
	}
	text, ok := block.Val("text").(string)
	if !ok {
		t.Fatalf("MCP content text = %s", jsonx.MarshalString(block.Val("text")))
	}
	v, err := jsonx.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	out, ok := jsonx.AsObject(v)
	if !ok {
		t.Fatalf("MCP payload = %s", text)
	}
	return out
}

func TestStdioWorkspaceRootsAreIsolatedAndSafe(t *testing.T) {
	static := t.TempDir()
	workspaceA := t.TempDir()
	workspaceB := t.TempDir()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	staticJSON, _ := json.Marshal(static)
	m, _, _ := newTestManager(t, fmt.Sprintf(`{"mcpServers":{"workspace":{"command":$EXE,"cwd":%s,"env":{"MCP_TEST_SERVER":"roots"}}}}`, staticJSON))
	m.Initialize(t.Context())

	call := func(session, path, host string) *jsonx.Object {
		t.Helper()
		ctx := WithWorkspace(t.Context(), session, path, host)
		result, err := m.CallTool(ctx, "workspace", "where", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return workspaceToolResult(t, result)
	}
	rootURI := func(path string) string {
		return "file://" + filepath.ToSlash(path)
	}
	assertCall := func(got *jsonx.Object, cwd string, roots string) {
		t.Helper()
		if got.Val("cwd") != cwd {
			t.Errorf("cwd = %v, want %s", got.Val("cwd"), cwd)
		}
		if jsonx.MarshalString(got.Val("roots")) != roots {
			t.Errorf("roots = %s, want %s", jsonx.MarshalString(got.Val("roots")), roots)
		}
		if got.Val("rootsAdvertised") != true {
			t.Errorf("roots capability was not advertised: %v", got.Val("rootsAdvertised"))
		}
	}

	// A workspace gets both the process cwd and the standard MCP root. Reusing
	// the same session/root reuses its long-lived process.
	a1 := call("thread-a", workspaceA, "")
	a2 := call("thread-a", workspaceA, "")
	assertCall(a1, workspaceA, fmt.Sprintf(`[{"uri":%q}]`, rootURI(workspaceA)))
	assertCall(a2, workspaceA, fmt.Sprintf(`[{"uri":%q}]`, rootURI(workspaceA)))
	if a1.Val("pid") != a2.Val("pid") {
		t.Errorf("same session/root started different processes: %v and %v", a1.Val("pid"), a2.Val("pid"))
	}

	// A different workspace, including a concurrent session, cannot observe A.
	b := call("thread-b", workspaceB, "")
	assertCall(b, workspaceB, fmt.Sprintf(`[{"uri":%q}]`, rootURI(workspaceB)))
	if b.Val("pid") == a1.Val("pid") {
		t.Errorf("different workspace reused process %v", b.Val("pid"))
	}
	changed := call("thread-a", workspaceB, "")
	assertCall(changed, workspaceB, fmt.Sprintf(`[{"uri":%q}]`, rootURI(workspaceB)))
	sv := m.get("workspace")
	if _, ok := sv.contextConns[contextConnKey{session: "thread-a", root: workspaceA}]; ok {
		t.Fatal("session workspace switch retained the old context connection")
	}

	// No workspace keeps the configured static cwd and exposes no guessed root.
	staticResult, err := m.CallTool(t.Context(), "workspace", "where", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	assertCall(workspaceToolResult(t, staticResult), static, `[]`)

	// Remote and missing paths are never passed to a local stdio process.
	remote := call("thread-remote", workspaceA, "remote-host")
	assertCall(remote, static, `[]`)
	gone := call("thread-gone", missing, "")
	assertCall(gone, static, `[]`)
}
