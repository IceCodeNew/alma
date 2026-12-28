package app

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestComposerBlanks(t *testing.T) {
	const prompt = "合并 {{ repo }} 后 {{ pr no. }} 再 {{清理}}。"
	a, tt := expandApp(t, 1200, 800, "")
	a.cmp.prompts = []api.Prompt{{ID: "p1", Name: "squash-merge", Content: prompt}}
	tt.Type("/squash")
	tt.SetPaced(true)
	tt.Key(0, ui.KeyEnter)
	tt.Type("alma")
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyBackspace)
	tt.Type("删除")
	tt.SetPaced(false)
	tt.Frame()
	tt.Type("!")
	gd1Eq(t, a.draft["t1"], "合并 alma 后 再 删除!。 ")
	gd1Eq(t, tt.HasText("Tab next · ⌫ skip"), false)
	for _, want := range []string{
		"合并 alma 后 再 删除。 ",
		"合并 alma 后 再 {{清理}}。 ",
		"合并 alma 后 {{ pr no. }} 再 {{清理}}。 ",
		prompt + " ",
	} {
		tt.Command("undo")
		gd1Eq(t, a.draft["t1"], want)
	}

	nrClickLast(t, tt, "Skip pr no.")
	tt.Type("XY")
	gd1Eq(t, a.draft["t1"], "合并 {{ repo }} 后 再 XY。 ")
	tt.Command("undo")
	gd1Eq(t, a.draft["t1"], "合并 {{ repo }} 后 再 {{清理}}。 ")
	tt.Command("undo")
	gd1Eq(t, a.draft["t1"], prompt+" ")
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyTab)
	tt.Key(ui.Shift, ui.KeyTab)
	tt.Type("B")
	gd1Eq(t, a.draft["t1"], "合并 {{ repo }} 后 B 再 {{清理}}。 ")
	a.draft["t1"] = ""
	tt.Frame()
	a.draft["t1"] = "{{ repo }} merges {{清理}} "
	tt.ClickAt(700, 200)
	gd1Eq(t, a.f6.inCmp, false)
	nrClickLast(t, tt, "Fill in 清理")
	tt.Type("A")
	nrClickLast(t, tt, "Fill in repo")
	tt.Key(0, ui.KeyDelete)
	tt.Type("XY")
	tt.Key(0, ui.KeyEnd)
	tt.Type("{{ pr no. }} {{other}}")
	_, known := tt.Find("Skip pr no.")
	_, other := tt.Find("Skip other")
	gd1Eq(t, known && !other, true)
	tt.Key(0, ui.KeyBackspace)
	gd1Eq(t, a.draft["t1"], "XYmerges A {{ pr no. }} {{other}")
	tt.Key(0, ui.KeyTab)
	gd1Eq(t, a.f6.inCmp, false)
}

func TestComposerAttachmentFocus(t *testing.T) {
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
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "prefs.json"))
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
