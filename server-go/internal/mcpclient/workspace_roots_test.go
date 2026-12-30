package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

func TestStdioWorkspaceRootsAreIsolatedAndSafe(t *testing.T) {
	static, wsA, wsB := t.TempDir(), t.TempDir(), t.TempDir()
	m, _, _ := newTestManager(t, fmt.Sprintf(`{"mcpServers":{"workspace":{"command":$EXE,"cwd":%q,"env":{"MCP_TEST_SERVER":"ok"}}}}`, static))
	m.Initialize(t.Context())

	call := func(t *testing.T, ctx context.Context, wantCwd, wantRoot string) int {
		t.Helper()
		res, err := m.CallTool(ctx, "workspace", "where", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(res)
		var wrap struct{ Content []struct{ Text string } }
		var got struct {
			Cwd             string
			PID             int
			Roots           json.RawMessage
			RootsAdvertised bool
		}
		if err := json.Unmarshal(raw, &wrap); err != nil || len(wrap.Content) != 1 {
			t.Fatalf("unexpected result: %s (%v)", raw, err)
		}
		if err := json.Unmarshal([]byte(wrap.Content[0].Text), &got); err != nil {
			t.Fatal(err)
		}
		wantRoots := `{"roots":[]}`
		if wantRoot != "" {
			wantRoots = fmt.Sprintf(`{"roots":[{"uri":%q}]}`, "file://"+filepath.ToSlash(wantRoot))
		}
		if got.Cwd != wantCwd || string(got.Roots) != wantRoots || !got.RootsAdvertised {
			t.Errorf("got %+v (roots=%s), want cwd=%s roots=%s advertised=true", got, got.Roots, wantCwd, wantRoots)
		}
		return got.PID
	}

	// Same session+root reuses its long-lived process; different workspace gets its own.
	pidA1 := call(t, WithWorkspace(t.Context(), "thread-a", wsA, ""), wsA, wsA)
	pidA2 := call(t, WithWorkspace(t.Context(), "thread-a", wsA, ""), wsA, wsA)
	if pidA1 != pidA2 {
		t.Errorf("same session/root started different processes: %d and %d", pidA1, pidA2)
	}
	if pidB := call(t, WithWorkspace(t.Context(), "thread-b", wsB, ""), wsB, wsB); pidB == pidA1 {
		t.Errorf("different workspace reused process %d", pidB)
	}

	// Switching a session's workspace replaces and closes the stale connection.
	sv := m.get("workspace")
	oldConn := sv.contextConns["thread-a"]
	call(t, WithWorkspace(t.Context(), "thread-a", wsB, ""), wsB, wsB)
	if sv.contextConns["thread-a"] == oldConn || len(sv.contextConns) != 2 {
		t.Fatalf("stale workspace connection retained: %+v", sv.contextConns)
	}
	select {
	case <-oldConn.done:
	default:
		t.Fatal("stale workspace connection was not closed")
	}

	// Absent, remote, and missing workspaces keep static cwd with empty roots.
	for name, ctx := range map[string]context.Context{
		"no-workspace": t.Context(),
		"remote":       WithWorkspace(t.Context(), "thread-remote", wsA, "remote-host"),
		"missing":      WithWorkspace(t.Context(), "thread-gone", filepath.Join(t.TempDir(), "does-not-exist"), ""),
	} {
		t.Run(name, func(t *testing.T) { call(t, ctx, static, "") })
	}
}
