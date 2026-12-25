package app

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type cmpKey struct {
	m ui.Modifiers
	k ui.Key
}

func cmpStep(tt *ui.Tester, ops ...any) {
	for _, op := range ops {
		switch v := op.(type) {
		case string:
			tt.Type(v)
		case ui.Key:
			tt.Key(0, v)
		case cmpKey:
			tt.Key(v.m, v.k)
		case int:
			for range v {
				tt.Frame()
			}
			continue
		}
		tt.Frame()
	}
}

func cmpTestApp(t *testing.T) (*App, func(bool, string, ...any)) {
	t.Helper()
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "prefs.json"))
	a, _ := liveApp()
	a.defaultModel = "p:m"
	a.threads = append(a.threads, api.Thread{ID: "t2", Title: "Other", UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	a.state("t2").data = &api.ThreadWithMessages{Thread: a.threads[1]}
	return a, func(ok bool, msg string, args ...any) {
		t.Helper()
		if !ok {
			t.Fatalf(msg, args...)
		}
	}
}

func TestComposerBlanks(t *testing.T) {
	const merge, three = "\u5408\u5E76 pr {{ repo }} {{ pr no. }}\u3002\u4E4B\u540E\u6E05\u7406\u5206\u652F", "{{a}} then {{b}} then {{c}}"
	start := func(content string) (*App, *ui.Tester, func(bool, string, ...any), func(string), func(string)) {
		a, ok := cmpTestApp(t)
		a.cmp.prompts = []api.Prompt{{ID: "p1", Name: "squash-merge", Content: content}}
		tt := ui.NewTester(a.View, 1200, 800)
		tt.Frame()
		a.cmp.refFocus = new("t1")
		tt.Frame()
		if content != "" {
			cmpStep(tt, "/squash", 1, ui.KeyEnter, 1)
		}
		return a, tt, ok,
			func(w string) {
				t.Helper()
				cmpStep(tt, 2)
				ok(a.draft["t1"] == w, "draft %q, want %q", a.draft["t1"], w)
			},
			func(l string) { t.Helper(); ok(tt.Click(l) == nil, "click %q", l); cmpStep(tt, 2) }
	}
	_, tt, ok, want, _ := start(merge)
	cmpStep(tt, "yetone/alma", ui.KeyTab, "#67")
	want("\u5408\u5E76 pr yetone/alma #67\u3002\u4E4B\u540E\u6E05\u7406\u5206\u652F ")
	ok(!tt.HasText("Tab next \u00B7 \u232B skip"), "bar visible")

	a, tt, ok, want, click := start(three)
	cmpStep(tt, ui.KeyTab, ui.KeyTab, cmpKey{ui.Shift, ui.KeyTab}, "B")
	want("{{a}} then B then {{c}} ")
	saved := a.draft["t1"]
	a.draft["t1"] = ""
	tt.Frame()
	a.draft["t1"] = saved
	tt.ClickAt(700, 200)
	cmpStep(tt, 2)
	ok(!a.f6.inCmp, "blur")
	click("Fill in a")
	cmpStep(tt, "A", ui.KeyEnd, "{{other}}")
	_, hasC := tt.Find("Skip c")
	_, hasOther := tt.Find("Skip other")
	ok(hasC && !hasOther, "prompt=%v other=%v", hasC, hasOther)
	cmpStep(tt, ui.KeyBackspace)
	want("A then B then {{c}} {{other}")
	cmpStep(tt, ui.KeyTab, 1)
	ok(!a.f6.inCmp, "Tab past last")
	for _, tc := range []struct {
		content, label, want, undo string
		key                        ui.Key
	}{
		{merge, "", "\u5408\u5E76 pr XY\u3002\u4E4B\u540E\u6E05\u7406\u5206\u652F ", merge + " ", ui.KeyBackspace},
		{"{{who}} merges", "", "XYmerges ", "", ui.KeyDelete},
		{three, "Skip b", "{{a}} then then XY ", three + " ", 0},
	} {
		a, tt, ok, want, click := start(tc.content)
		skip := func() {
			if tc.label != "" {
				click(tc.label)
			} else {
				cmpStep(tt, tc.key)
			}
		}
		skip()
		if tc.undo != "" {
			ok(a.draft["t1"] != tc.undo, "skip failed")
			tt.Command("undo")
			want(tc.undo)
			skip()
		}
		cmpStep(tt, "XY")
		want(tc.want)
	}
	a, tt, _, want, _ = start("")
	a.cmp.prompts[0].Content = three
	cmpStep(tt, "/squash")
	tt.SetPaced(true)
	tt.Key(0, ui.KeyEnter)
	tt.Type("one")
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyBackspace)
	tt.Type("three")
	tt.SetPaced(false)
	cmpStep(tt, 1, "!")
	want("one then then three! ")
}

func TestComposerFocusAndUndo(t *testing.T) {
	a, ok := cmpTestApp(t)
	a.draft["t1"], a.draft["t2"] = "hello", "other draft"
	tt := ui.NewTester(a.View, 1200, 800)
	tt.Frame()
	a.cmp.caret, a.cmp.caretKey, a.cmp.refFocus = 2, "t1", new("t1")
	cmpStep(tt, 2)
	a.cmp.atts = map[string][]*cmpAtt{"t1": {{id: "f", name: "f.txt", mediaType: "text/plain"}}}
	cmpStep(tt, 2, "X")
	ok(a.draft["t1"] == "heXllo", "caret: %q", a.draft["t1"])
	for i := 0; !tt.Focused("Attach files") && i < 40; i++ {
		cmpStep(tt, ui.KeyTab)
	}
	a.cmpRemoveAtt("t1", "f")
	cmpStep(tt, 2)
	ok(a.f6.inCmp, "remove focus")
	a.cmp.atts["t2"] = []*cmpAtt{{id: "g", name: "g.txt", mediaType: "text/plain"}}
	for i := 0; !tt.Focused("Attach files") && i < 40; i++ {
		cmpStep(tt, ui.KeyTab)
	}
	a.navigate("t2")
	cmpStep(tt, 2)
	ok(!a.f6.inCmp, "stole focus")
	cmdZ, cmdRZ := cmpKey{ui.Cmd, ui.KeyZ}, cmpKey{ui.Cmd | ui.Shift, ui.KeyZ}
	open := func(title string) {
		r, _ := tt.Find(title)
		tt.Advance(time.Second)
		tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
		tt.Frame()
	}
	open("Hello")
	a.cmp.refFocus = new("t1")
	cmpStep(tt, 1, ui.KeyEnd, "!")
	open("Other")
	cmpStep(tt, cmdZ, cmdRZ)
	ok(a.draft["t1"] == "heXllo!" && a.draft["t2"] == "other draft", "t2 leak: %q/%q", a.draft["t1"], a.draft["t2"])
	cmpStep(tt, ui.KeyEnd, "mine", cmdZ)
	ok(a.draft["t2"] == "other draft", "t2 undo")
	open("Hello")
	cmpStep(tt, cmdZ, cmdRZ)
	ok(a.draft["t1"] == "heXllo!", "t1 leak")
	a, ok = cmpTestApp(t)
	t.Cleanup(a.Close)
	a.models, a.cvs.loaded, a.cvs.trees = []api.Model{{ID: "m", ProviderID: "p", Name: "m"}}, true, cvSplitInsert(nil, "t1", "t2", "right")
	a.cmpInit()
	ph := a.ux24Placeholder("t2", "shot.png", "image/png", 10)
	a.draft["t2"] = "first"
	tt = ui.NewTester(a.View, 1440, 800)
	tt.Frame()
	send := tt.FindAll("Send Message")
	r := send[0]
	if len(send) == 2 && send[1].X > r.X {
		r = send[1]
	}
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	cmpStep(tt, 1, "next")
	ok(a.cmp.held["t2"] == "first" && a.draft["t2"] == "next" && a.draft["t1"] == "", "held: %q/%q", a.draft["t1"], a.draft["t2"])
	_ = tt.Click("Type a message...")
	cmpStep(tt, "a")
	a.ux24Failed("t2")
	a.cmpRemoveAtt("t2", ph.id)
	cmpStep(tt, 1, "b")
	ok(a.draft["t1"] == "ab" && a.draft["t2"] == "first\nnext", "fail: %q/%q", a.draft["t1"], a.draft["t2"])
	a = New()
	t.Cleanup(a.Close)
	testDockAgentsCleanup(t, a)
	a.cv.page = "/agents"
	sels, shown := map[string]*hdcSel{}, "p1"
	for _, id := range []string{"p1", "p2"} {
		bk, _ := testHerdrChatStore(t, id, nil)
		sels[id] = &hdcSel{HostID: "local", Backend: bk, Pane: herdr.ChatPane{ID: id, Agent: "claude", Cwd: "/tmp/" + id}}
	}
	hdcTestSelect = func(*App) *hdcSel { return sels[shown] }
	t.Cleanup(func() { hdcTestSelect = nil })
	a.artS().open, a.bpS().focusLoaded, a.bpS().focusMode, a.bpS().fcExpanded = true, true, true, true
	tt = ui.NewTester(func(c *ui.Context) { a.bpFloating(c, theme.Light()) }, 1200, 800)
	dockFillSettle(tt)
	d1, d2 := a.hdcSt().draft("local:p1"), a.hdcSt().draft("local:p2")
	d1.focus, d2.text = true, "other draft"
	for _, fn := range []func(){nil, func() { tt.Type("secret") }, func() { shown = "p2" }, func() { tt.Key(ui.Cmd, ui.KeyZ) }} {
		if fn != nil {
			fn()
		}
		dockFillSettle(tt)
	}
	ok(d1.text == "secret" && d2.text == "other draft", "herdr: %q/%q", d1.text, d2.text)
}
