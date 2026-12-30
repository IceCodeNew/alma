package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// A thread opened from its sidebar row has the caret in its composer, as
// in T3Code (#29179), going to it and coming back.
func TestUx21FocusBack(t *testing.T) {
	a, _ := liveApp()
	a.postQuiet = func(func()) {} // No UI loop to dispatch background polls.
	a.threads = append(a.threads, api.Thread{ID: "t2", Title: "Other", UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	a.state("t2").data = &api.ThreadWithMessages{Thread: a.threads[1]}
	a.defaultModel = "p:m"
	tt := ui.NewTester(a.View, 1200, 800)
	tt.Frame()
	r, ok := tt.Find("Add files and more")
	if !ok {
		t.Fatalf("no composer: %v", tt.Texts())
	}
	tt.ClickAt(r.X+40, r.Y-30) // the textarea, above the toolbar
	tt.Frame()
	if !a.f6.inCmp {
		t.Fatal("click did not focus the composer")
	}
	tt.Type("secret")
	a.draft["t2"] = "other draft"
	o, _ := tt.Find("Other")
	tt.ClickAt(o.X+o.W/2, o.Y+o.H/2)
	tt.Frame()
	tt.Frame()
	if a.current != "t2" {
		t.Fatalf("current %q", a.current)
	}
	if !a.f6.inCmp {
		t.Error("t2 opened from the sidebar without the caret in its composer")
	}
	checkScope := func(want string) {
		t.Helper()
		tt.Key(ui.Cmd, ui.KeyZ)
		gd1Eq(t, a.draft[a.current], want)
		tt.Key(ui.Cmd|ui.Shift, ui.KeyZ)
		gd1Eq(t, a.draft[a.current], want)
	}
	checkScope("other draft")
	tt.Command("selectAll")
	tt.Type("mine")
	tt.Key(ui.Cmd, ui.KeyZ)
	gd1Eq(t, a.draft["t2"], "other draft")
	tt.Command("redo")
	gd1Eq(t, a.draft["t2"], "mine")
	tt.Command("undo")
	h, _ := tt.Find("Hello")
	tt.ClickAt(h.X+h.W/2, h.Y+h.H/2)
	tt.Frame()
	tt.Frame()
	if !a.f6.inCmp {
		t.Fatal("back in t1, the composer lost the focus")
	}
	checkScope("secret")

	// Adding an attachment keeps the caret. Removing it refocuses only this chat.
	a.cmp.caret, a.cmp.caretKey = 2, "t1"
	tt.Frame()
	a.cmp.atts = map[string][]*cmpAtt{"t1": {{id: "f", name: "f.txt"}}, "t2": {{id: "g", name: "g.txt"}}}
	tt.Frame()
	tt.Type("X")
	gd1Eq(t, a.draft["t1"], "seXcret")
	if err := tt.Click("Add files and more"); err != nil {
		t.Fatal(err)
	}
	a.cmpRemoveAtt("t1", "f")
	tt.Frame()
	gd1Eq(t, a.f6.inCmp, true)
	if err := tt.Click("Other"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if a.current != "t2" {
		t.Fatalf("current %q after returning to the other chat", a.current)
	}
}

func TestComposerHeldSendFocus(t *testing.T) {
	a, tt := inputBugApp(t)
	t.Cleanup(a.Close)
	a.models = []api.Model{{ID: "m", ProviderID: "p", Name: "m"}}
	a.cvs.loaded, a.cvs.trees = true, cvSplitInsert(nil, "t1", "t2", "right")
	ph := a.ux24Placeholder("t2", "shot.png", "image/png", 10)
	a.draft["t2"] = "first"
	tt.Frame()
	nrClickLast(t, tt, "Send message")
	tt.Type("next")
	gd1Eq(t, a.cmp.held["t2"], "first")
	gd1Eq(t, a.draft["t2"], "next")
	gd1Eq(t, a.draft["t1"], "")
	gd1Eq(t, tt.Click(alField), nil)
	tt.Type("a")
	a.ux24Failed("t2")
	a.cmpRemoveAtt("t2", ph.id)
	tt.Frame()
	tt.Type("b")
	gd1Eq(t, a.draft["t1"], "ab")
	gd1Eq(t, a.draft["t2"], "first\nnext")
}
