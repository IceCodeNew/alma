package app

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func narrowComposerLabels(a *App, project, model string) {
	a.cmp.models = []api.CmpModel{{ProviderID: "demo", ProviderType: "openai", ID: "astra", Name: model,
		Capabilities: api.CmpCaps{FunctionCalling: true, Reasoning: true}}}
	ws := a.cmpWs()
	ws.at = time.Now()
	ws.list = []api.CmpWorkspace{{ID: "demo", Name: project}}
}

func checkHomeToolbar(t *testing.T, tt *ui.Tester, project, model string, wantWidth float32) (float32, float32) {
	t.Helper()
	field := narrowFind(t, tt, cmpFieldName(true))
	attach := narrowFind(t, tt, "Attach files")
	btn := narrowFind(t, tt, "Model: "+model)
	send := narrowFind(t, tt, "Send message")
	if field.W != wantWidth {
		t.Errorf("composer width %.1f, want %.1f", field.W, wantWidth)
	}
	if attach.X < field.X || btn.W < 29 || btn.X+btn.W > send.X ||
		send.X+send.W > field.X+field.W || send.X+send.W-attach.X < field.W-16 {
		t.Errorf("toolbar overflow: attach %+v model %+v send %+v", attach, btn, send)
	}
	p := narrowFind(t, tt, project)
	if p.W < 24 || p.X+p.W > btn.X {
		t.Errorf("project label %+v missing or overlapping the model button %+v", p, btn)
	}
	m, visible := tt.Find(model)
	if visible != (wantWidth >= 468) || (visible && m.W < 24) || m.X+m.W > btn.X+btn.W {
		t.Errorf("model label %+v in button %+v, visible %v", m, btn, visible)
	}
	t.Logf("field %.1f toolbar %.1f project %.1f model %.1f", field.W, send.X+send.W-attach.X, p.W, m.W)
	return p.W, m.W
}

func TestHomeComposerLabels(t *testing.T) {
	const project = "desktop-release-notes"
	const model = "GPT-6.3 Astra · routing group for engineering"
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	fa6ZoomReset()
	t.Cleanup(fa6ZoomReset)
	for _, tc := range []struct {
		name      string
		width     int
		sidebar   float32
		chatWidth string
		wantWidth float32
	}{
		{"standard", 1200, 0, "", 820},
		{"narrow-setting", 1200, 0, "narrow", 700},
		{"wide", 1200, 0, "wide", 1040},
		{"full", 1200, 0, "full", 1148},
		{"sidebar", 1200, 480, "", 668},
		{"medium", 720, 0, "", 668},
		{"threshold", 520, 0, "", 468},
		{"compact", 519, 0, "", 467},
		{"narrow", 360, 0, "", 308},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New()
			a.threadsReady = true
			a.sidebarShown = tc.sidebar > 0
			expandThemes(a, "win98")
			a.settingsTree["ui"] = map[string]any{"chatWidth": tc.chatWidth, "sidebarWidth": float64(tc.sidebar)}
			a.sbApplySettings(a.settingsTree)
			a.draftModel = "demo:astra"
			narrowComposerLabels(a, project, model)
			ws := a.cmpWs()
			ws.homeSet, ws.homeID = true, new("demo")
			var projectW, modelW float32
			tt := ui.NewTester(func(c *ui.Context) {
				a.View(c)
				projectW, _ = c.MeasureText(0, ui.Span{Text: project, Size: 11, Weight: 500})
				modelW, _ = c.MeasureText(0, ui.Span{Text: model, Size: textXs, Weight: 500})
			}, tc.width, 650)
			narrowSettle(tt)
			expandShot(t, tt, "home-"+tc.name)
			field := narrowFind(t, tt, cmpFieldName(true))
			if field.X < tc.sidebar+26 || field.X+field.W > float32(tc.width)-26 {
				t.Errorf("field %+v outside the pane gutters", field)
			}
			p, m := checkHomeToolbar(t, tt, project, model, tc.wantWidth)
			if tc.wantWidth >= 668 && (p+1 < projectW || m+1 < modelW) {
				t.Errorf("project %.1f needs %.1f, model %.1f needs %.1f", p, projectW, m, modelW)
			}
		})
	}
}

func TestComposerLongLabels(t *testing.T) {
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	fa6ZoomReset()
	t.Cleanup(fa6ZoomReset)
	project := strings.Repeat("Project", 60)
	model := strings.Repeat("Model", 80)
	t.Run("thread", func(t *testing.T) {
		a, ts := liveApp()
		ts.data.Model, ts.data.WorkspaceID = "demo:astra", new("demo")
		narrowComposerLabels(a, project, model)
		tt := ui.NewTester(a.View, 1200, 650)
		narrowSettle(tt)
		p, m := narrowFind(t, tt, project), narrowFind(t, tt, model)
		if p.W < 77.5 || p.W > 78.5 || m.W < 199.5 || m.W > 200.5 {
			t.Errorf("thread label widths %.1f and %.1f, want 78 and 200", p.W, m.W)
		}
	})
	for _, tc := range []struct{ name, project, model, button, menu string }{
		{"long-project", project, "GPT-6.3", "Model: GPT-6.3", "astra"},
		{"long-model", "release", model, "Select project", "Search projects…"},
		{"both", project, model, "Model: " + model, "astra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New()
			expandThemes(a, "win98")
			a.threadsReady, a.sidebarShown, a.draftModel = true, false, "demo:astra"
			narrowComposerLabels(a, tc.project, tc.model)
			if tc.name == "both" {
				a.cmpInit()
				a.cmp.tools[""] = &cmpSel{ids: []string{"demo"}}
				a.cmp.models[0].Capabilities.ImageOutput = true
				a.settingsTree["whisper"] = map[string]any{"enabled": true}
				a.settingsTree["chat"] = map[string]any{"incognitoByDefault": true}
			}
			ws := a.cmpWs()
			ws.homeSet, ws.homeID = true, new("demo")
			tt := ui.NewTester(a.View, 1200, 650)
			for _, w := range []int{1200, 519, 520} {
				tt.SetSize(w, 650)
				narrowSettle(tt)
				checkHomeToolbar(t, tt, tc.project, tc.model, float32(min(820, w-52)))
			}
			expandShot(t, tt, "home-"+tc.name)
			if err := tt.Click(tc.button); err != nil {
				t.Fatal(err)
			}
			narrowSettle(tt)
			narrowFind(t, tt, tc.menu)
		})
	}
}

func TestComposerNarrowsWithWindow(t *testing.T) {
	a := New()
	a.threadsReady = true
	for _, w := range []int{1200, 640, 480} {
		tt := ui.NewTester(a.View, w, 800)
		tt.Frame()
		send, ok := tt.Find("Send message")
		attach, ok2 := tt.Find("Add files and more")
		if !ok || !ok2 {
			t.Fatalf("w=%d: composer missing: %v", w, tt.Texts())
		}
		if right := send.X + send.W; right > float32(w)-16 {
			t.Errorf("w=%d: send button ends at %.0f, past the window's edge", w, right)
		}
		if w == 1200 {
			if span := send.X + send.W - attach.X; span < 440 {
				t.Errorf("full width: composer toolbar spans %.0f, want at least 440", span)
			}
		}
	}
}
