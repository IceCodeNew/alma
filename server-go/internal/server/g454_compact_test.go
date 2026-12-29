package server

import (
	"path/filepath"
	"testing"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/modelcaps"
	"github.com/yetone/alma/server-go/internal/schema"
	"github.com/yetone/alma/server-go/internal/store"
	"github.com/yetone/alma/server-go/internal/turns"
)

func compactCheckServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("ALMA_USER_DATA_DIR", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "chat_threads.db")
	ctx := t.Context()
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

	provider("chat", "openai", 1)
	thread("active", "chat:main", "active-u1", "active-a1")
	return &Server{db: db, cfg: Config{DataDir: dir}, nodeEnv: []string{"TZ=UTC", "HOME=" + dir, "USERPROFILE=" + dir},
		turns: &turns.Runner{}, Caps: new(modelcaps.Catalog)}
}

// G454: compactThread's own answers before the compaction, as Node gives
// them: fewer than two messages, no summary model, a model string that
// does not parse, a missing or disabled provider; a plugin summary
// provider, and a type Go does not build, stay Node's.
func TestG454CompactChecks(t *testing.T) {
	ctx := t.Context()
	s := compactCheckServer(t)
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
	mustExec(t, s.DB(), `INSERT OR REPLACE INTO app_settings (id, settings_data, created_at, updated_at) VALUES ('default', '{"chat":{"autoCompact":{"summaryModel":"plugin:y:p:m"}}}', 'x', 'x')`)
	if _, _, _, why := s.planCompactManual(ctx, "none", ""); why != "compact: plugin summary provider" {
		t.Errorf("settings summary model: %q", why)
	}
	// Node up: Node's.
	if _, _, why := s.compactManualGo(ctx, "none", ""); why != "compact: Node up" {
		t.Errorf("Node up: %q", why)
	}
}

func TestCompactionAfterSummaryProviderRemoval(t *testing.T) {
	ctx := t.Context()
	s := compactCheckServer(t)
	db := s.DB()
	const saved = `{"chat":{"autoCompact":{"summaryModel":"dedicated:group/fast:v2"}}}`
	mustExec(t, db, `INSERT OR REPLACE INTO app_settings (id, settings_data, created_at, updated_at) VALUES ('default', ?, 'x', 'x')`, saved)
	checkSummary := func(wantProvider, wantModel string) {
		t.Helper()
		compact := s.turnCompactInputs(ctx, db, "active", "chat", "main")
		has, isTurn, why := turnSummaryInputs(ctx, db, "chat:main", "chat", "main", compact, "")
		if !has || isTurn != (wantProvider == "chat") || why != "" {
			t.Errorf("auto summary for %s:%s: has=%t isTurn=%t (%s)", wantProvider, wantModel, has, isTurn, why)
		}
		summary, why := presendSummaryInputs(ctx, db, "chat:main", compact, nil)
		if why != "" || summary == nil || summary.Val("providerId") != wantProvider || summary.Val("modelId") != wantModel {
			t.Errorf("want %s:%s, got %s (%s)", wantProvider, wantModel, jsonx.MarshalString(summary), why)
		}
	}
	const addProvider = `INSERT INTO providers (id, name, type, models, available_models, api_key, enabled, created_at, updated_at)
		VALUES ('dedicated', 'Summary', 'openai', '[]', '[]', 'k-test', ?, 'x', 'x')`
	mustExec(t, db, addProvider, 1)
	checkSummary("dedicated", "group/fast:v2")
	mustExec(t, db, `DELETE FROM providers WHERE id = 'dedicated'`)
	checkSummary("chat", "main")
	// Manual compaction must route to the thread's plugin. The model in
	// the request body sets the budget, not the destination of the summary.
	if _, status, answer, why := s.planCompactManual(ctx, "plug", "off:other"); status != 0 || why != "compact: plugin summary provider" {
		t.Errorf("manual compaction after deletion: %d %s %q", status, jsonx.MarshalString(answer), why)
	}
	mustExec(t, db, addProvider, 0)
	if _, status, answer, _ := s.planCompactManual(ctx, "plug", ""); status != 400 || answer.Val("error") != "Summary model provider not found or disabled" {
		t.Errorf("disabled summary provider: %d %s", status, jsonx.MarshalString(answer))
	}
	compact := s.turnCompactInputs(ctx, db, "active", "chat", "main")
	if has, _, why := turnSummaryInputs(ctx, db, "chat:main", "chat", "main", compact, ""); has || why != "" {
		t.Errorf("disabled auto summary: has=%t (%s)", has, why)
	}
	mustExec(t, db, `UPDATE providers SET enabled = 1 WHERE id = 'dedicated'`)
	checkSummary("dedicated", "group/fast:v2")
}

func TestManualCompactionWithAutoOff(t *testing.T) {
	s := compactCheckServer(t)
	db := s.DB()
	const saved = `{"chat":{"autoCompact":{"enabled":false,"summaryModel":"missing:fast"}}}`
	mustExec(t, db, `INSERT OR REPLACE INTO app_settings (id, settings_data, created_at, updated_at) VALUES ('default', ?, 'x', 'x')`, saved)
	check := func(want string) {
		t.Helper()
		if _, status, _, why := s.planCompactManual(t.Context(), "plug", ""); status != 0 || why != want {
			t.Errorf("manual compaction: got %d %q, want %q", status, why, want)
		}
	}
	check("compact: plugin summary provider")
	mustExec(t, db, `ALTER TABLE providers RENAME TO unavailable`)
	check("compact: summary provider unread")
}
