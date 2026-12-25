package quotas

// The coding agents' own logins.

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yetone/alma/server-go/internal/acproutes"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/lazyre"
)

func obj(v any) *jsonx.Object { o, _ := jsonx.AsObject(v); return o }

func text(o *jsonx.Object, k string) string {
	if o == nil {
		return ""
	}
	v, _ := o.Val(k).(string)
	return v
}

func num(o *jsonx.Object, k string) (float64, bool) {
	if o == nil {
		return 0, false
	}
	switch v := o.Val(k).(type) {
	case float64:
		return v, true
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	}
	return 0, false
}

func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// ---- Codex -----------------------------------------------------------------

const (
	codexEvery = time.Minute
	codexDays  = 7          // day folders looked at
	codexFiles = 12         // records read, newest first
	codexTail  = 256 * 1024 // of a record, which can be gigabytes
	codexHead  = 64 * 1024  // the first line says the provider
	codexFresh = 15 * time.Minute
)

var codexProviderRe = lazyre.New(`"model_provider"\s*:\s*"([^"]*)"`)

// Codex reads the limits Codex noted in its newest session records. Nothing
// is asked of the vendor.
func Codex(homes func() []string) Source {
	return Source{Name: "codex", Every: codexEvery, Read: func(context.Context, bool) ([]Account, bool) {
		type read struct {
			Account
			at time.Time
		}
		var all []read
		for _, home := range homes() {
			if a, at, ok := codexAccount(home, time.Now()); ok {
				all = append(all, read{a, at})
			}
		}
		// Two homes may hold one login: the newer numbers stand.
		sort.SliceStable(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
		var out []Account
	next:
		for _, r := range all {
			for _, o := range out {
				if resetTogether(o, r.Account) {
					continue next
				}
			}
			out = append(out, r.Account)
		}
		return out, true
	}}
}

type record struct {
	path string
	at   time.Time
	size int64
}

// codexRecords are the newest records of home, newest first.
func codexRecords(home string) []record {
	root := filepath.Join(home, "sessions")
	days := []string{root}
	for range 3 { // year, month, day
		var next []string
		for i := len(days) - 1; i >= 0 && len(next) < codexDays; i-- {
			es, err := os.ReadDir(days[i])
			if err != nil {
				continue
			}
			for j := len(es) - 1; j >= 0 && len(next) < codexDays; j-- {
				if es[j].IsDir() {
					next = append(next, filepath.Join(days[i], es[j].Name()))
				}
			}
		}
		sort.Strings(next)
		days = next
	}
	var out []record
	for _, d := range days {
		es, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range es {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			if fi, err := e.Info(); err == nil {
				out = append(out, record{filepath.Join(d, e.Name()), fi.ModTime(), fi.Size()})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.After(out[j].at) })
	if len(out) > codexFiles {
		out = out[:codexFiles]
	}
	return out
}

// codexAccount is home's login as its newest record with limits tells it.
func codexAccount(home string, now time.Time) (Account, time.Time, bool) {
	for _, rec := range codexRecords(home) {
		f, err := os.Open(rec.path)
		if err != nil {
			continue
		}
		a, ok := codexLimits(f, rec.size, now)
		f.Close()
		if ok {
			return a, rec.at, true
		}
	}
	return Account{}, time.Time{}, false
}

func codexLimits(f io.ReaderAt, size int64, now time.Time) (Account, bool) {
	head := make([]byte, min(size, codexHead))
	n, _ := f.ReadAt(head, 0)
	// Another provider's limits are not the ChatGPT login's.
	if m := codexProviderRe.FindSubmatch(head[:n]); m != nil && string(m[1]) != "openai" {
		return Account{}, false
	}
	tail := make([]byte, min(size, codexTail))
	n, _ = f.ReadAt(tail, size-int64(len(tail)))
	lines := bytes.Split(tail[:n], []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"rate_limits"`)) {
			continue
		}
		v, err := jsonx.Parse(lines[i])
		if err != nil {
			continue
		}
		p := obj(obj(v).Val("payload"))
		if p == nil {
			continue
		}
		rl := obj(p.Val("rate_limits"))
		if rl == nil {
			continue
		}
		if id := text(rl, "limit_id"); id != "" && id != "codex" {
			continue // one model's own allowance
		}
		a := Account{Provider: "codex", Name: "Codex", Plan: text(rl, "plan_type"), own: true}
		for _, slot := range []string{"primary", "secondary"} {
			w := obj(rl.Val(slot))
			used, ok := num(w, "used_percent")
			if !ok {
				continue
			}
			mins, _ := num(w, "window_minutes")
			win := Window{Name: windowName(mins, slot), Used: used}
			if at, ok := num(w, "resets_at"); ok && at > 0 {
				win.ResetsAt = time.Unix(int64(at), 0).UTC().Format(time.RFC3339)
			}
			a.Windows = append(a.Windows, win)
		}
		if len(a.Windows) == 0 {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, text(obj(v), "timestamp")); err == nil && now.Sub(t) > codexFresh {
			a.AsOf = t.UTC().Format(time.RFC3339)
		}
		return a, true
	}
	return Account{}, false
}

// windowName is a window's name in Magpie's words, which the app
// translates.
func windowName(minutes float64, slot string) string {
	switch {
	case minutes >= 4*60 && minutes <= 6*60:
		return "5 hours"
	case minutes >= 6*24*60 && minutes <= 8*24*60:
		return "7 days"
	case minutes >= 28*24*60 && minutes <= 31*24*60:
		return "Monthly"
	case minutes > 0 && minutes < 24*60:
		return jsonx.ToString(float64(int(minutes/60+.5))) + " hours"
	case minutes > 0:
		return jsonx.ToString(float64(int(minutes/(24*60)+.5))) + " days"
	case slot == "primary":
		return "5 hours"
	}
	return "7 days"
}

// ---- Claude Code -----------------------------------------------------------

const (
	claudeEvery = 10 * time.Minute
	claudeFresh = 15 * time.Minute
	claudeInUse = 24 * time.Hour
)

// Claude reads the Claude Pro/Max login: what Claude Code noted of it when
// that is fresh, else what the vendor answers live. The vendor is asked only
// when Claude Code is signed in and was used since the last read, or when
// the person wants new numbers.
func Claude(home func() string, signedIn func() bool, live func(ctx context.Context) *jsonx.Object) Source {
	path := func() string { return filepath.Join(home(), ".claude.json") }
	return Source{
		Name: "claude", Every: claudeEvery,
		Due: func(last time.Time) bool { return modTime(path()).After(last) },
		Read: func(ctx context.Context, refresh bool) ([]Account, bool) {
			data, _ := os.ReadFile(path())
			v, _ := jsonx.Parse(data)
			conf := obj(v)
			var login *jsonx.Object
			if conf != nil {
				login = obj(conf.Val("oauthAccount"))
			}
			if login == nil && !signedIn() {
				return nil, true
			}
			a := Account{Provider: "claude", Name: "Claude Code", own: true, Account: text(login, "emailAddress")}
			noted, at := claudeNoted(conf)
			if !refresh && len(noted) > 0 && time.Since(at) < claudeFresh {
				a.Windows = noted
				return []Account{a}, true
			}
			var q *jsonx.Object
			if refresh || time.Since(modTime(path())) < claudeInUse {
				q = live(ctx)
			}
			for _, k := range [][2]string{{"fiveHour", "5 hours"}, {"sevenDay", "7 days"}, {"sevenDayOpus", "7 days · Opus"}, {"sevenDaySonnet", "7 days · Sonnet"}} {
				var w *jsonx.Object
				if q != nil {
					w = obj(q.Val(k[0]))
				}
				if used, ok := num(w, "utilization"); ok {
					a.Windows = append(a.Windows, Window{Name: k[1], Used: used, ResetsAt: text(w, "resetsAt")})
				}
			}
			if len(a.Windows) > 0 {
				a.Plan = text(q, "subscriptionType")
				return []Account{a}, true
			}
			if len(noted) > 0 { // the vendor gave no answer: the older numbers, dated
				a.Windows, a.AsOf = noted, at.UTC().Format(time.RFC3339)
				return []Account{a}, true
			}
			return nil, false
		},
	}
}

// claudeNoted is cachedUsageUtilization of ~/.claude.json, where Claude Code
// keeps its last look at the limits.
func claudeNoted(conf *jsonx.Object) ([]Window, time.Time) {
	if conf == nil {
		return nil, time.Time{}
	}
	c := obj(conf.Val("cachedUsageUtilization"))
	if c == nil {
		return nil, time.Time{}
	}
	ms, _ := num(c, "fetchedAtMs")
	u := obj(c.Val("utilization"))
	if u == nil || ms <= 0 {
		return nil, time.Time{}
	}
	var out []Window
	for _, k := range [][2]string{{"five_hour", "5 hours"}, {"seven_day", "7 days"}, {"seven_day_opus", "7 days · Opus"}, {"seven_day_sonnet", "7 days · Sonnet"}} {
		w := obj(u.Val(k[0]))
		if used, ok := num(w, "utilization"); ok {
			out = append(out, Window{Name: k[1], Used: used, ResetsAt: text(w, "resets_at")})
		}
	}
	return out, time.UnixMilli(int64(ms))
}

// ---- Antigravity -----------------------------------------------------------

const agyEvery = 15 * time.Minute

// newest is when a file of dir last changed.
func newest(dir string) (at time.Time) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return at
	}
	for _, e := range es {
		if fi, err := e.Info(); err == nil && fi.ModTime().After(at) {
			at = fi.ModTime()
		}
	}
	return at
}

// Agy reads `agy usage`, when the Antigravity CLI is signed in here and one
// of its conversations went on since the last read: the command starts agy
// and asks the vendor.
func Agy(home func() string, usage func(ctx context.Context) ([]acproutes.Window, error)) Source {
	dir := func() string { return filepath.Join(home(), ".gemini", "antigravity-cli") }
	return Source{
		Name: "agy", Every: agyEvery,
		Due: func(last time.Time) bool { return newest(filepath.Join(dir(), "conversations")).After(last) },
		Read: func(ctx context.Context, _ bool) ([]Account, bool) {
			// Signed out, agy would ask for a login nobody wanted.
			if modTime(filepath.Join(dir(), "antigravity-oauth-token")).IsZero() {
				return nil, true
			}
			rows, err := usage(ctx)
			if err != nil || len(rows) == 0 {
				return nil, false
			}
			a := Account{Provider: "agy", Name: "Antigravity", own: true}
			for _, r := range rows {
				name := r.Window
				switch name {
				case "fiveHour":
					name = "5 hours"
				case "weekly":
					name = "Weekly"
				}
				a.Windows = append(a.Windows, Window{Name: name, Group: r.Group, Used: 100 - r.Remaining, ResetsAt: r.ResetsAt})
			}
			return []Account{a}, true
		},
	}
}
