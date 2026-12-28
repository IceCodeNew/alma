package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// Skills lead the "/" menu in their own section above Commands and Prompts,
// with "All skills" folding long lists when browsing "/", while typing an
// exact command or skill name still promotes it to row 0 so Enter runs it.
func TestCmpSlashPromptsLead(t *testing.T) {
	a, ts := liveApp()
	a.cmpInit()
	ts.data.Model = "claude:opus"
	a.threads[0].Model = "claude:opus"
	a.cmp.models = []api.CmpModel{{ProviderID: "claude", ProviderType: "acp", ID: "opus", Name: "Opus"}}
	a.tk.acp = map[string]*tkACPList{"t1\x00claude": {cmds: []api.TkACPCommand{{Name: "review"}, {Name: "init"}, {Name: "pr-comments"}}}}
	a.tk.plugins = []api.TkPluginCommand{{ID: "lint.run", Title: "Lint"}, {ID: "diff", Title: "Show changes"}}
	a.cmp.skillList = []api.SKSkill{{ID: "pdf", Name: "pdf", Enabled: true}}
	a.cmp.prompts = []api.Prompt{
		{ID: "1", Name: "notes", Content: "Write the review of this pdf"},
		{ID: "2", Name: "review PR", Content: "Look at the diff"},
		{ID: "3", Name: "diff notes", Content: "What changed"},
		{ID: "4", Name: "lint fixes", Content: "Tidy up"},
	}

	for search, want := range map[string][]string{
		"rev":      {"/review", "/prompts:review PR", "/prompts:notes"},
		"review":   {"/review", "/prompts:review PR", "/prompts:notes"},
		"Review":   {"/review", "/prompts:review PR", "/prompts:notes"},
		"pd":       {"/skills:pdf", "/prompts:notes"},
		"prompts:": {"/prompts:notes", "/prompts:review PR", "/prompts:diff notes", "/prompts:lint fixes"},
		"pr":       {"/pr-comments", "/prompts:review PR", "/prompts:notes", "/prompts:diff notes", "/prompts:lint fixes"},
		// A plugin's command is typed by its ID, not by its title.
		"diff": {"/diff", "/prompts:diff notes", "/prompts:review PR"},
		"lint": {"/lint.run", "/prompts:lint fixes"},
	} {
		var got []string
		for _, it := range a.cmpSlashRefresh("t1", "/"+search).items {
			if it.kind != cmpSlashBuiltIn && !cmpSlashIsMore(it.kind) {
				got = append(got, it.label)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("/%s lists %q, want %q", search, got, want)
		}
	}

	// On empty "/", Skills come FIRST, followed by Commands, then Prompts.
	s0 := a.cmpSlashRefresh("t1", "/")
	if len(s0.items) == 0 || s0.items[0].label != "/skills:pdf" {
		t.Errorf("empty / first row = %q, want /skills:pdf", s0.items[0].label)
	}

	// Typing an exact built-in command ("/compact") still puts it first.
	if it := a.cmpSlashRefresh("t1", "/compact").items[0]; it.label != "/compact" {
		t.Errorf("/compact first row = %q, want /compact", it.label)
	}

	// The row picked out with the arrow keys is not carried to another query.
	a.cmpSlashRefresh("t1", "/revie").sel = 1
	if s := a.cmpSlashRefresh("t1", "/review"); s.items[s.sel].label != "/review" {
		t.Errorf("/review picks out %s, want /review", s.items[s.sel].label)
	}
}

// Another query starts at its first row, in sight: the list stayed scrolled
// to where the arrow keys had taken it, and Enter took a row out of view.
func TestCmpSlashNewQueryScrollsBack(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "prefs.json"))
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	a, _ := liveApp()
	a.cmpInit()
	a.cmp.models = []api.CmpModel{{ProviderID: "p", ProviderName: "P", ProviderType: "openai", ID: "m", Name: "M"}}
	a.defaultModel = "p:m"
	for i := range 30 {
		a.cmp.prompts = append(a.cmp.prompts, api.Prompt{ID: fmt.Sprint(i), Name: fmt.Sprintf("step %02d", i), Content: "Do it"})
	}
	a.newChat()
	tt := ui.NewTester(a.View, 1100, 760)
	step := func() {
		for range 6 {
			tt.Advance(50 * time.Millisecond)
			tt.Frame()
		}
	}
	step()
	tt.Type("/")
	step()
	first, ok := tt.Find("/prompts:step 00")
	if !ok {
		t.Fatalf("the list is not open: %q", tt.Texts())
	}
	for range 20 {
		tt.Key(0, ui.KeyDown)
		step()
	}
	if r, _ := tt.Find("/prompts:step 00"); r.Y >= first.Y {
		t.Fatalf("the arrow keys did not scroll the list: %v, was %v", r, first)
	}
	tt.Type("s")
	step()
	if s := a.cmp.slash; s.sel != 0 || s.items[0].label != "/prompts:step 00" {
		t.Fatalf("/s picks out %d of %v", s.sel, s.items[0].label)
	}
	if r, ok := tt.Find("/prompts:step 00"); !ok || r.H < first.H {
		t.Errorf("%v of the first row is in sight, want all of %v", r, first)
	}
}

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
	undo := func(steps ...string) {
		t.Helper()
		for _, want := range steps {
			tt.Command("undo")
			gd1Eq(t, a.draft["t1"], want)
		}
	}
	undo(
		"合并 alma 后 再 删除。 ",
		"合并 alma 后 再 {{清理}}。 ",
		"合并 alma 后 {{ pr no. }} 再 {{清理}}。 ",
		prompt+" ",
	)

	nrClickLast(t, tt, "Skip pr no.")
	tt.Type("XY")
	gd1Eq(t, a.draft["t1"], "合并 {{ repo }} 后 再 XY。 ")
	undo("合并 {{ repo }} 后 再 {{清理}}。 ", prompt+" ")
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
	gd1Eq(t, hasFind(tt, "Skip pr no."), true)
	gd1Eq(t, hasFind(tt, "Skip other"), false)
	tt.Key(0, ui.KeyBackspace)
	gd1Eq(t, a.draft["t1"], "XYmerges A {{ pr no. }} {{other}")
	tt.Key(0, ui.KeyTab)
	gd1Eq(t, a.f6.inCmp, false)
}
