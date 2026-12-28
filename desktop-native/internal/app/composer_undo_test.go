package app

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestComposerBlanks(t *testing.T) {
	const merge = "合并 pr {{ repo }} {{ pr no. }}。之后清理分支"
	const three = "{{a}} then {{b}} then {{c}}"
	start := func(content string, paced bool) (*App, *ui.Tester) {
		a, tt := expandApp(t, 1200, 800, "")
		a.cmp.prompts = []api.Prompt{{ID: "p1", Name: "squash-merge", Content: content}}
		tt.Type("/squash")
		tt.SetPaced(paced)
		tt.Key(0, ui.KeyEnter)
		return a, tt
	}
	a, tt := start(merge, false)
	tt.Key(0, ui.KeyBackspace)
	gd1Eq(t, a.draft["t1"], "合并 pr {{ pr no. }}。之后清理分支 ")
	tt.Type("XY")
	gd1Eq(t, a.draft["t1"], "合并 pr XY。之后清理分支 ")
	tt.Command("undo")
	tt.Command("undo")
	gd1Eq(t, a.draft["t1"], merge+" ")
	tt.Type("yetone/alma")
	tt.Key(0, ui.KeyTab)
	tt.Type("#67")
	gd1Eq(t, a.draft["t1"], "合并 pr yetone/alma #67。之后清理分支 ")
	gd1Eq(t, tt.HasText("Tab next · ⌫ skip"), false)

	a, tt = start("{{who}} merges", false)
	tt.Key(0, ui.KeyDelete)
	tt.Type("XY")
	gd1Eq(t, a.draft["t1"], "XYmerges ")

	a, tt = start(three, false)
	nrClickLast(t, tt, "Skip b")
	gd1Eq(t, a.draft["t1"], "{{a}} then then {{c}} ")
	tt.Type("XY")
	gd1Eq(t, a.draft["t1"], "{{a}} then then XY ")
	tt.Command("undo")
	tt.Command("undo")
	gd1Eq(t, a.draft["t1"], three+" ")
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyTab)
	tt.Key(ui.Shift, ui.KeyTab)
	tt.Type("B")
	gd1Eq(t, a.draft["t1"], "{{a}} then B then {{c}} ")
	saved := a.draft["t1"]
	a.draft["t1"] = ""
	tt.Frame()
	a.draft["t1"] = saved
	tt.ClickAt(700, 200)
	gd1Eq(t, a.f6.inCmp, false)
	nrClickLast(t, tt, "Fill in a")
	tt.Type("A")
	tt.Key(0, ui.KeyEnd)
	tt.Type("{{other}}")
	_, hasC := tt.Find("Skip c")
	_, hasOther := tt.Find("Skip other")
	gd1Eq(t, hasC && !hasOther, true)
	tt.Key(0, ui.KeyBackspace)
	gd1Eq(t, a.draft["t1"], "A then B then {{c}} {{other}")
	tt.Key(0, ui.KeyTab)
	gd1Eq(t, a.f6.inCmp, false)

	a, tt = start(three, true)
	tt.Type("one")
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyBackspace)
	tt.Type("three")
	tt.SetPaced(false)
	tt.Frame()
	tt.Type("!")
	gd1Eq(t, a.draft["t1"], "one then then three! ")
}

func TestComposerFocusAndUndo(t *testing.T) {
	a, tt := inputBugApp(t)
	a.draft["t2"], a.draft["t1"] = "hello", "other draft"
	a.cmp.caret, a.cmp.caretKey = 2, "t2"
	tt.Frame()
	a.cmp.atts = map[string][]*cmpAtt{"t2": {{id: "f", name: "f.txt"}}, "t1": {{id: "g", name: "g.txt"}}}
	tt.Frame()
	tt.Type("X")
	gd1Eq(t, a.draft["t2"], "heXllo")
	toolbar := func() {
		for i := 0; !tt.Focused("Attach files") && i < 40; i++ {
			tt.Key(0, ui.KeyTab)
		}
		gd1Eq(t, tt.Focused("Attach files"), true)
	}
	toolbar()
	a.cmpRemoveAtt("t2", "f")
	tt.Frame()
	gd1Eq(t, a.f6.inCmp, true)
	toolbar()
	a.navigate("t1")
	tt.Frame()
	gd1Eq(t, a.f6.inCmp, false)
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

func TestHerdrComposerUndo(t *testing.T) {
	a := New()
	t.Cleanup(a.Close)
	testDockAgentsCleanup(t, a)
	a.cv.page = "/agents"
	bk, _ := testHerdrChatStore(t, "p1", nil)
	sel := &hdcSel{HostID: "local", Backend: bk, Pane: herdr.ChatPane{ID: "p1", Agent: "claude", Cwd: "/tmp/p1"}}
	hdcTestSelect = func(*App) *hdcSel { return sel }
	t.Cleanup(func() { hdcTestSelect = nil })
	a.artS().open, a.bpS().focusLoaded, a.bpS().focusMode, a.bpS().fcExpanded = true, true, true, true
	tt := ui.NewTester(func(c *ui.Context) { a.bpFloating(c, theme.Light()) }, 1200, 800)
	d1, d2 := a.hdcSt().draft("local:p1"), a.hdcSt().draft("local:p2")
	d1.focus, d2.text = true, "other draft"
	dockFillSettle(tt)
	tt.Type("secret")
	sel = &hdcSel{HostID: "local", Backend: bk, Pane: herdr.ChatPane{ID: "p2", Agent: "claude", Cwd: "/tmp/p2"}}
	dockFillSettle(tt)
	tt.Key(ui.Cmd, ui.KeyZ)
	gd1Eq(t, d1.text, "secret")
	gd1Eq(t, d2.text, "other draft")
}
