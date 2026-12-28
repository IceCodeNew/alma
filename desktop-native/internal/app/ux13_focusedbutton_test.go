package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func inputBugApp(t *testing.T) (*App, *ui.Tester) {
	a, _ := liveApp()
	a.postQuiet = func(func()) {} // No UI loop to dispatch background polls.
	a.threads = append(a.threads, api.Thread{ID: "t2", Title: "Other", UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	a.state("t2").data = &api.ThreadWithMessages{Thread: a.threads[1]}
	a.defaultModel = "p:m"
	tt := ui.NewTester(a.View, 1200, 800)
	tt.Frame()
	o, ok := tt.Find("Other")
	if !ok {
		t.Fatalf("no row: %v", tt.Texts())
	}
	tt.ClickAt(o.X+o.W/2, o.Y+o.H/2)
	tt.Frame()
	tt.Frame()
	if a.current != "t2" || !a.f6.inCmp {
		t.Fatalf("setup: current %q inCmp %v", a.current, a.f6.inCmp)
	}
	return a, tt
}

// Back in the title bar returns to t1: what is typed next must reach t1's composer.
func TestInputBugBackButton(t *testing.T) {
	a, tt := inputBugApp(t)
	if err := tt.Click("Back to “Hello”"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if a.current != "t1" {
		t.Fatalf("current %q", a.current)
	}
	tt.Type("x")
	tt.Frame()
	tt.Frame()
	if a.draft["t1"] != "x" {
		t.Fatalf("typed after Back: draft[t1]=%q inCmp=%v", a.draft["t1"], a.f6.inCmp)
	}
}

// Clicking the open thread's own row (coming back from the dock, a side chat...).
func TestInputBugActiveRow(t *testing.T) {
	a, tt := inputBugApp(t)
	o, _ := tt.Find("Other")
	tt.Advance(time.Second) // not a double click with the click that opened it
	tt.ClickAt(o.X+o.W/2, o.Y+o.H/2)
	tt.Frame()
	tt.Frame()
	tt.Type("y")
	tt.Frame()
	tt.Frame()
	if a.draft["t2"] != "y" {
		t.Fatalf("typed after clicking the open row: draft[t2]=%q inCmp=%v", a.draft["t2"], a.f6.inCmp)
	}
}

// A reply fails (or suggestions, a queue, a question card arrive) while
// the user composes with an input method: the composer must not be rebuilt.
func TestInputBugBannerKeepsComposition(t *testing.T) {
	a, ts := liveApp()
	a.defaultModel = "p:m"
	tt := ui.NewTester(a.View, 1200, 800)
	tt.Frame()
	tt.Frame()
	tt.Type("hi ")
	tt.Frame()
	tt.Compose("nihao", 5)
	tt.Frame()
	ts.lastError = "boom"
	tt.Frame()
	tt.Frame()
	if !tt.HasText("boom") {
		t.Fatalf("no banner: %v", tt.Texts())
	}
	if on, _ := tt.TextInputActive(); !on {
		t.Fatal("the composer lost focus")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := a.draft[a.current]; got != "hi nihao" {
		t.Fatalf("composition lost: draft %q", got)
	}
}

// A double click on the open row still renames; typing goes to the rename field.
func TestInputBugActiveRowDoubleClickRenames(t *testing.T) {
	a, tt := inputBugApp(t)
	o, _ := tt.Find("Other")
	tt.Advance(time.Second)
	tt.ClickAt(o.X+o.W/2, o.Y+o.H/2)
	tt.ClickAt(o.X+o.W/2, o.Y+o.H/2)
	for i := 0; i < 4; i++ {
		tt.Frame()
	}
	if a.renaming != "t2" {
		t.Fatalf("renaming %q", a.renaming)
	}
	tt.Type("Z")
	tt.Frame()
	tt.Frame()
	if a.draft["t2"] != "" {
		t.Fatalf("typing during rename went to the composer: renameText %q draft %q", a.renameText, a.draft["t2"])
	}
}
