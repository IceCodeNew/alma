package quotas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/acproutes"
	"github.com/yetone/alma/server-go/internal/jsonx"
)

func write(t *testing.T, path, body string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func limits(at time.Time, id string, five, week float64, reset time.Time) string {
	b, _ := json.Marshal(map[string]any{"timestamp": at.UTC().Format(time.RFC3339Nano), "type": "event_msg", "payload": map[string]any{
		"type": "token_count", "rate_limits": map[string]any{
			"limit_id": id, "plan_type": "pro", "credits": nil,
			"primary":   map[string]any{"used_percent": five, "window_minutes": 300, "resets_at": reset.Unix()},
			"secondary": map[string]any{"used_percent": week, "window_minutes": 10080, "resets_at": reset.Add(72 * time.Hour).Unix()},
		}}})
	return string(b) + "\n"
}

func meta(provider string) string {
	return `{"timestamp":"2026-12-25T10:00:00Z","type":"session_meta","payload":{"id":"x","model_provider":"` + provider + `"}}` + "\n"
}

func session(home string, at time.Time, name string) string {
	return filepath.Join(home, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"), "rollout-"+name+".jsonl")
}

func TestCodexReadsItsNewestRecord(t *testing.T) {
	home, now := t.TempDir(), time.Now()
	reset := now.Add(2 * time.Hour).Truncate(time.Second)
	old := now.Add(-30 * time.Hour)
	write(t, session(home, old, "a"), meta("openai")+limits(old, "codex", 90, 90, reset), old)
	// The newest with the ChatGPT login: its last word counts, and another
	// model's own allowance after it does not.
	at := now.Add(-time.Minute)
	write(t, session(home, at, "b"), meta("openai")+limits(at.Add(-time.Hour), "codex", 5, 6, reset)+limits(at, "codex", 12.5, 38, reset)+
		limits(at, "codex_spark", 99, 99, reset)+`{"type":"response_item","payload":{"text":"\"rate_limits\" in words"}}`+"\n", at)
	// Newer still, but through another provider.
	write(t, session(home, now, "c"), meta("custom")+limits(now, "", 77, 77, reset), now)

	src := Codex(func() []string { return []string{home, t.TempDir()} })
	got, ok := src.Read(context.Background(), false)
	if !ok || len(got) != 1 {
		t.Fatalf("ok %v, %+v", ok, got)
	}
	a := got[0]
	if a.Plan != "pro" || a.AsOf != "" || len(a.Windows) != 2 {
		t.Fatalf("%+v", a)
	}
	if w := a.Windows[0]; w.Name != "5 hours" || w.Used != 12.5 || w.ResetsAt != reset.UTC().Format(time.RFC3339) {
		t.Errorf("five hours: %+v", w)
	}
	if w := a.Windows[1]; w.Name != "7 days" || w.Used != 38 {
		t.Errorf("the week: %+v", w)
	}
}

// A record can be gigabytes: only its end is read, wherever that falls.
func TestCodexReadsOnlyTheEnd(t *testing.T) {
	home, now := t.TempDir(), time.Now()
	at := now.Add(-3 * time.Hour)
	body := meta("openai") + strings.Repeat(`{"type":"response_item","payload":{"text":"`+strings.Repeat("x", 1000)+`"}}`+"\n", 600) +
		limits(at, "codex", 41, 42, now.Add(time.Hour))
	write(t, session(home, at, "big"), body, at)
	got, _ := Codex(func() []string { return []string{home} }).Read(context.Background(), false)
	if len(got) != 1 || got[0].Windows[0].Used != 41 {
		t.Fatalf("%+v", got)
	}
	if got[0].AsOf == "" {
		t.Error("numbers from three hours ago are not dated")
	}
}

// Two homes with one login are one account, with the newer numbers.
func TestCodexHomesWithOneLogin(t *testing.T) {
	one, two, other, now := t.TempDir(), t.TempDir(), t.TempDir(), time.Now()
	reset := now.Add(2 * time.Hour)
	write(t, session(one, now, "a"), meta("openai")+limits(now, "codex", 10, 10, reset), now.Add(-time.Hour))
	write(t, session(two, now, "b"), meta("openai")+limits(now, "codex", 20, 20, reset.Add(time.Second)), now)
	write(t, session(other, now, "c"), meta("openai")+limits(now, "codex", 30, 30, reset.Add(-time.Hour)), now)
	got, _ := Codex(func() []string { return []string{one, two, other} }).Read(context.Background(), false)
	if len(got) != 2 || got[0].Windows[0].Used+got[1].Windows[0].Used != 50 {
		t.Fatalf("%+v", got)
	}
}

func claudeConf(at time.Time, used float64) string {
	b, _ := json.Marshal(map[string]any{
		"oauthAccount": map[string]any{"emailAddress": "me@example.com", "organizationRole": "admin"},
		"cachedUsageUtilization": map[string]any{"fetchedAtMs": at.UnixMilli(), "utilization": map[string]any{
			"five_hour": map[string]any{"utilization": used, "resets_at": "2099-01-01T00:00:00.123456+00:00"},
			"seven_day": map[string]any{"utilization": 61, "resets_at": "2099-01-03T00:00:00+00:00"}, "seven_day_opus": nil,
		}}})
	return string(b)
}

func TestClaudeAsksTheVendorOnlyWhenItMust(t *testing.T) {
	home, now := t.TempDir(), time.Now()
	conf := filepath.Join(home, ".claude.json")
	asked, answer := 0, `{"fiveHour":{"utilization":7,"resetsAt":"2099-01-01T00:00:00Z"},"sevenDay":{"utilization":8},"subscriptionType":"max"}`
	src := Claude(func() string { return home }, func() bool { return false }, func(context.Context) *jsonx.Object {
		asked++
		v, _ := jsonx.Parse([]byte(answer))
		return obj(v)
	})
	read := func(refresh bool) ([]Account, bool) { return src.Read(context.Background(), refresh) }

	if got, ok := read(false); !ok || got != nil || asked != 0 {
		t.Fatalf("no Claude here: %v %+v, asked %d", ok, got, asked)
	}
	write(t, conf, `{"numStartups":3}`, now)
	if got, _ := read(true); got != nil || asked != 0 {
		t.Fatalf("signed out: %+v, asked %d", got, asked)
	}
	write(t, conf, claudeConf(now.Add(-time.Minute), 44), now)
	if got, _ := read(false); len(got) != 1 || got[0].Windows[0].Used != 44 || got[0].AsOf != "" || asked != 0 {
		t.Fatalf("Claude's own fresh note: %+v, asked %d", got, asked)
	}
	write(t, conf, claudeConf(now.Add(-48*time.Hour), 44), now.Add(-30*time.Hour))
	if got, _ := read(false); len(got) != 1 || got[0].Windows[0].Used != 44 || got[0].AsOf == "" || asked != 0 {
		t.Fatalf("not used today: %+v, asked %d", got, asked)
	}
	if got, _ := read(true); len(got) != 1 || got[0].Windows[0].Used != 7 || got[0].Plan != "max" || got[0].Account != "me@example.com" || asked != 1 {
		t.Fatalf("asked for: %+v, asked %d", got, asked)
	}
	write(t, conf, claudeConf(now.Add(-time.Hour), 44), now)
	if got, _ := read(false); got[0].Windows[0].Used != 7 || asked != 2 {
		t.Fatalf("in use, the note an hour old: %+v, asked %d", got, asked)
	}
	answer = `{}`
	if got, ok := read(false); !ok || got[0].Windows[0].Used != 44 || got[0].AsOf == "" || len(got[0].Windows) != 2 {
		t.Fatalf("no answer: %v %+v", ok, got)
	}
	if src.Due(now.Add(time.Minute)) || !src.Due(now.Add(-time.Minute)) {
		t.Error("due follows Claude's use")
	}
}

func TestAgyOnlyWhenSignedIn(t *testing.T) {
	home, ran := t.TempDir(), 0
	src := Agy(func() string { return home }, func(context.Context) ([]acproutes.Window, error) {
		ran++
		if ran > 1 {
			return nil, errors.New("no")
		}
		return []acproutes.Window{{Group: "Gemini", Window: "fiveHour", Remaining: 90}, {Group: "Gemini", Window: "weekly", Remaining: 25.5, ResetsAt: "2099-01-01T00:00:00Z"}}, nil
	})
	if got, ok := src.Read(context.Background(), true); !ok || got != nil || ran != 0 {
		t.Fatalf("signed out: %+v, ran %d", got, ran)
	}
	write(t, filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), "x", time.Now())
	got, ok := src.Read(context.Background(), false)
	if !ok || len(got) != 1 || got[0].Windows[0] != (Window{Name: "5 hours", Group: "Gemini", Used: 10}) || got[0].Windows[1].Used != 74.5 || got[0].Windows[1].Name != "Weekly" {
		t.Fatalf("%v %+v", ok, got)
	}
	if _, ok = src.Read(context.Background(), false); ok {
		t.Error("a failed run counts as an answer")
	}
}

func fixed(name string, every time.Duration, read func() ([]Account, bool)) Source {
	return Source{Name: name, Every: every, Read: func(context.Context, bool) ([]Account, bool) { return read() }}
}

func TestOneLoginIsShownOnce(t *testing.T) {
	at := time.Now().Add(time.Hour).UTC()
	reset := at.Format(time.RFC3339)
	near := at.Add(20 * time.Second).Format(time.RFC3339Nano)
	s := &Service{Sources: []Source{
		fixed("claude", time.Hour, func() ([]Account, bool) {
			return []Account{{Provider: "claude", Name: "Claude Code", Account: "Me@example.com", own: true, Windows: []Window{{Name: "5 hours", Used: 1}}}}, true
		}),
		fixed("codex", time.Hour, func() ([]Account, bool) {
			return []Account{{Provider: "codex", Name: "Codex", own: true, Windows: []Window{{Name: "7 days", Used: 2, ResetsAt: reset}}}}, true
		}),
		fixed("agy", time.Hour, func() ([]Account, bool) {
			return []Account{{Provider: "agy", Name: "Antigravity", own: true, Windows: []Window{{Name: "Weekly", Used: 3}}}}, true
		}),
		fixed("magpie", time.Hour, func() ([]Account, bool) {
			return []Account{
				{Provider: "claude", Name: "Claude Code", Account: "me@example.com", Windows: []Window{{Name: "5 hours", Used: 4}}},
				{Provider: "codex", Name: "Codex", Account: "Work", Windows: []Window{{Name: "7 days", Used: 5, ResetsAt: near}}},
				{Provider: "agy-tui", Name: "Antigravity", Account: "else@example.com", Windows: []Window{{Name: "Weekly", Used: 6}}},
				{Provider: "deepseek", Name: "DeepSeek", Balance: "$7.00"},
				{Provider: "words", Name: "Words", Windows: []Window{{Name: "Page", Text: "open"}}},
				{Provider: "none", Name: "None"},
			}, true
		}),
	}}
	got, pending := s.Accounts(context.Background(), false)
	var names []string
	for _, a := range got {
		names = append(names, a.Provider)
	}
	if want := "agy claude codex agy-tui deepseek"; strings.Join(names, " ") != want || pending {
		t.Fatalf("%v, pending %v; want %s", names, pending, want)
	}
}

func TestReadsBehindTheAnswer(t *testing.T) {
	now := time.Now()
	hold, reads, fail := make(chan struct{}), 0, false
	reset := now.Add(10 * time.Minute)
	s := &Service{Now: func() time.Time { return now }, Sources: []Source{fixed("codex", time.Minute, func() ([]Account, bool) {
		<-hold
		reads++
		return []Account{{Provider: "codex", Name: "Codex", own: true, Windows: []Window{{Name: "5 hours", Used: float64(reads), ResetsAt: reset.Format(time.RFC3339)}}}}, !fail
	})}}
	if got, pending := s.Accounts(context.Background(), false); len(got) != 0 || !pending {
		t.Fatalf("a slow read holds the answer: %+v %v", got, pending)
	}
	close(hold)
	used := func() float64 {
		t.Helper()
		got, pending := s.Accounts(context.Background(), false)
		if len(got) != 1 || pending {
			t.Fatalf("%+v, pending %v", got, pending)
		}
		return got[0].Windows[0].Used
	}
	if u := used(); u != 1 {
		t.Fatalf("used %v: the read under way was not waited for", u)
	}
	now = now.Add(30 * time.Second)
	if u := used(); u != 1 {
		t.Fatalf("read again within the minute (%v)", u)
	}
	now = now.Add(time.Minute)
	if u := used(); u != 2 {
		t.Fatalf("not read again after the minute (%v)", u)
	}
	// Past its reset, a window is whole again, whatever was last read.
	fail = true
	now = now.Add(20 * time.Minute)
	got, _ := s.Accounts(context.Background(), false)
	if w := got[0].Windows[0]; w.Used != 0 || w.ResetsAt != "" {
		t.Errorf("after the reset: %+v", w)
	}
	if got[0].AsOf == "" {
		t.Error("numbers from before the reads failed are not dated")
	}
}

// A plan that ended weeks ago isn't all there: past a week without newer
// numbers, a window after its reset is unknown.
func TestOldNumbersAreForgotten(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	const day = 24 * time.Hour
	windows := []Window{
		{Name: "5 hours", Used: 40, ResetsAt: at(-20 * day)}, {Name: "7 days", Used: 61, ResetsAt: at(-15 * day)}, {Name: "7 days · Opus"},
		{Name: "month", Used: 30, ResetsAt: at(day)}, {Name: "credits", Text: "$5"},
	}
	read := func(asOf string) (out []string) {
		s := &Service{Now: func() time.Time { return now }, Sources: []Source{fixed("claude", time.Minute, func() ([]Account, bool) {
			return []Account{{Provider: "claude", Name: "Claude Code", own: true, AsOf: asOf, Windows: windows}}, true
		})}}
		s.Accounts(context.Background(), true)
		got, _ := s.Accounts(context.Background(), false)
		for _, a := range got {
			for _, w := range a.Windows {
				out = append(out, fmt.Sprint(w.Name, " ", w.Used))
			}
		}
		return out
	}
	if got := read(at(-21 * day)); fmt.Sprint(got) != "[month 30 credits 0]" {
		t.Errorf("three weeks old: %q", got)
	}
	// Two days old, they are whole again after the reset, as before.
	if got := read(at(-2 * day)); fmt.Sprint(got) != "[5 hours 0 7 days 0 7 days · Opus 0 month 30 credits 0]" {
		t.Errorf("two days old: %q", got)
	}
	windows = windows[:3]
	if got := read(at(-21 * day)); got != nil {
		t.Errorf("nothing known, yet shown: %q", got)
	}
}

func TestServeShape(t *testing.T) {
	s := &Service{Sources: []Source{fixed("m", time.Hour, func() ([]Account, bool) {
		return []Account{{Provider: "cursor", Icon: "cursor", Name: "Cursor", Account: "a@example.com", Plan: "pro", Windows: []Window{
			{Name: "Month", Used: 130, ResetsAt: "2099-01-01T00:00:00Z"}, {Name: "Credits", Text: "12 left"}, {Name: "On-demand", Display: "$0.00", Unlimited: true},
		}}}, true
	})}}
	w := httptest.NewRecorder()
	if err := s.serve(w, httptest.NewRequest("GET", "/api/quotas", nil), nil, false); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Accounts) != 1 {
		t.Fatalf("%v %s", err, w.Body)
	}
	id, _ := got.Accounts[0]["id"].(string)
	if !strings.HasPrefix(id, "cursor:") || strings.Contains(id, "example") {
		t.Errorf("id %q", id)
	}
	want := `"provider":"cursor","icon":"cursor","name":"Cursor","account":"a@example.com","plan":"pro","windows":[` +
		`{"name":"Month","used":100,"resetsAt":"2099-01-01T00:00:00Z"},{"name":"Credits","text":"12 left"},{"name":"On-demand","used":0,"display":"$0.00","unlimited":true}]}]}`
	if !strings.Contains(w.Body.String(), want) {
		t.Errorf("got  %s\nwant …%s", w.Body, want)
	}
}
