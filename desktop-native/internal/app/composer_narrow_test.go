package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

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
			a.cmp.models = []api.CmpModel{{ProviderID: "demo", ProviderType: "openai", ID: "astra", Name: model,
				Capabilities: api.CmpCaps{FunctionCalling: true, Reasoning: true}}}
			ws := a.cmpWs()
			ws.at, ws.homeSet, ws.homeID = time.Now(), true, new("demo")
			ws.list = []api.CmpWorkspace{{ID: "demo", Name: project}}
			var projectW, modelW float32
			tt := ui.NewTester(func(c *ui.Context) {
				a.View(c)
				projectW, _ = c.MeasureText(0, ui.Span{Text: project, Size: 11, Weight: 500})
				modelW, _ = c.MeasureText(0, ui.Span{Text: model, Size: textXs, Weight: 500})
			}, tc.width, 650)
			narrowSettle(tt)
			expandShot(t, tt, "home-"+tc.name)
			field := narrowFind(t, tt, cmpFieldName(true))
			attach := narrowFind(t, tt, "Attach files")
			btn := narrowFind(t, tt, "Model: "+model)
			send := narrowFind(t, tt, "Send message")
			p := narrowFind(t, tt, project)
			m, visible := tt.Find(model)
			t.Logf("field %.1f toolbar %.1f project %.1f/%.1f model %.1f/%.1f", field.W, send.X+send.W-attach.X, p.W, projectW, m.W, modelW)
			if field.W != tc.wantWidth || field.X < tc.sidebar+26 || field.X+field.W > float32(tc.width)-26 {
				t.Errorf("field %+v, want width %.0f within the pane gutters", field, tc.wantWidth)
			}
			if attach.X < field.X || btn.W < 29 || btn.X+btn.W > send.X ||
				send.X+send.W > field.X+field.W || send.X+send.W-attach.X < field.W-16 {
				t.Errorf("toolbar overflow: attach %+v model %+v send %+v", attach, btn, send)
			}
			if visible != (tc.wantWidth >= 468) || m.X+m.W > btn.X+btn.W {
				t.Errorf("model label %+v in button %+v, visible %v", m, btn, visible)
			}
			if tc.wantWidth >= 668 && (p.W+1 < projectW || m.W+1 < modelW) {
				t.Errorf("project %.1f needs %.1f, model %.1f needs %.1f", p.W, projectW, m.W, modelW)
			}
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
