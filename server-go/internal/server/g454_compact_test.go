package server

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/schema"
	"github.com/yetone/alma/server-go/internal/store"
	"github.com/yetone/alma/server-go/internal/turns"
)

// G454: compactThread's own answers before the compaction, as Node gives
// them: fewer than two messages, no summary model, a model string that
// does not parse, a missing or disabled provider; a plugin summary
// provider, and a type Go does not build, stay Node's.
func TestG454CompactChecks(t *testing.T) {
	t.Setenv("ALMA_USER_DATA_DIR", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "chat_threads.db")
	ctx := context.Background()
	if _, err := schema.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	thread := func(id, model string, ids ...string) {
		t.Helper()
		exec(`INSERT INTO chat_threads (id, title, model, metadata, created_at, updated_at) VALUES (?, 'T', ?, ?, '2026-03-01T10:00:00.000Z', '2026-03-01T10:00:00.000Z')`,
			id, model, `{"activePath":`+jsonx.MarshalString(ids)+`,"_activePathRebuilt":true,`+
				`"chronology":{"firstUserMessageAt":"2026-03-01T10:00:00.000Z","lastUserMessageAt":"2026-03-01T10:00:00.000Z","coverage":"active-path"}}`)
		parent := any(nil)
		for i, m := range ids {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			at := "2026-03-01T10:00:0" + string(rune('0'+i)) + ".000Z"
			exec(`INSERT INTO chat_messages (id, thread_id, parent_id, message, timestamp, metadata, created_at, updated_at) VALUES (?, ?, ?, ?, ?, '{}', ?, ?)`,
				m, id, parent, `{"id":"`+m+`","role":"`+role+`","parts":[{"type":"text","text":"hello"}]}`, at, at, at)
			parent = m
		}
	}
	provider := func(id, typ string, enabled int) {
		exec(`INSERT INTO providers (id, name, type, models, available_models, api_key, enabled, created_at, updated_at) VALUES (?, ?, ?, '[]', '[]', 'k-test', ?, 'x', 'x')`,
			id, id, typ, enabled)
	}
	provider("off", "openai", 0)
	provider("odd", "made-up", 1)
	thread("one", "off:m", "one-u1")
	thread("none", "", "none-u1", "none-a1")
	thread("bad", "nocolon", "bad-u1", "bad-a1")
	thread("gone", "missing:m", "gone-u1", "gone-a1")
	thread("off", "off:m", "off-u1", "off-a1")
	thread("plug", "plugin:x:p:m", "plug-u1", "plug-a1")
	thread("odd", "odd:m", "odd-u1", "odd-a1")

	s := &Server{db: db, cfg: Config{DataDir: dir}, nodeEnv: []string{"TZ=UTC", "HOME=" + dir, "USERPROFILE=" + dir},
		turns: &turns.Runner{}, Caps: new(modelcaps.Catalog)}
	for _, c := range []struct{ thread, status, answer, why string }{
		{"one", "200", `{"success":false,"compactedCount":0,"savedTokens":0,"code":"nothing_to_compact","error":"Nothing to compact"}`, ""},
		{"none", "400", `{"success":false,"error":"No model configured for summarization"}`, ""},
		{"bad", "400", `{"success":false,"error":"Invalid summary model configuration"}`, ""},
		{"gone", "400", `{"success":false,"error":"Summary model provider not found or disabled"}`, ""},
		{"off", "400", `{"success":false,"error":"Summary model provider not found or disabled"}`, ""},
		{"plug", "0", "null", "compact: plugin summary provider"},
		{"odd", "0", "null", "compact: summary provider type"},
	} {
		plan, status, answer, why := s.planCompactManual(ctx, c.thread, "")
		got := jsonx.MarshalString(status)
		if plan != nil || got != c.status || jsonx.MarshalString(answer) != c.answer || why != c.why {
			t.Errorf("%s: %s %s %q", c.thread, got, jsonx.MarshalString(answer), why)
		}
	}
	// The settings' summary model comes first.
	exec(`INSERT OR REPLACE INTO app_settings (id, settings_data, created_at, updated_at) VALUES ('default', '{"chat":{"autoCompact":{"summaryModel":"plugin:y:p:m"}}}', 'x', 'x')`)
	if _, _, _, why := s.planCompactManual(ctx, "none", ""); why != "compact: plugin summary provider" {
		t.Errorf("settings summary model: %q", why)
	}
	// Node up: Node's.
	if _, _, why := s.compactManualGo(ctx, "none", ""); why != "compact: Node up" {
		t.Errorf("Node up: %q", why)
	}

	provider("chat", "openai", 1)
	exec(`UPDATE app_settings SET settings_data = '{"chat":{"autoCompact":{"summaryModel":"off:group/fast:v2"}}}' WHERE id = 'default'`)
	checkAuto := func(pid, mid string, available bool) {
		t.Helper()
		compact := s.turnCompactInputs(ctx, db, "none", "chat", "main")
		has, isTurn, why := turnSummaryInputs(ctx, db, "chat:main", "chat", "main", compact, "")
		if has != available || isTurn != (pid == "chat") || why != "" {
			t.Errorf("auto %s:%s: has=%t isTurn=%t %q", pid, mid, has, isTurn, why)
		}
		summary, why := presendSummaryInputs(ctx, db, "chat:main", compact, nil)
		if why != "" || summary.Val("providerId") != pid || summary.Val("modelId") != mid {
			t.Errorf("want %s:%s, got %v %q", pid, mid, summary, why)
		}
	}
	checkAuto("off", "group/fast:v2", false)
	exec(`DELETE FROM providers WHERE id = 'off'`)
	checkAuto("chat", "main", true)
	provider("off", "openai", 1)
	checkAuto("off", "group/fast:v2", true)
	exec(`UPDATE app_settings SET settings_data = '{"chat":{"autoCompact":{"enabled":false,"summaryModel":"missing:fast"}}}' WHERE id = 'default'`)
	if _, status, _, why := s.planCompactManual(ctx, "plug", "off:other"); status != 0 || why != "compact: plugin summary provider" {
		t.Errorf("missing: %d %q", status, why)
	}
	exec(`ALTER TABLE providers RENAME TO unavailable`)
	if _, status, _, why := s.planCompactManual(ctx, "plug", ""); status != 0 || why != "compact: summary provider unread" {
		t.Errorf("unreadable: %d %q", status, why)
	}
}
