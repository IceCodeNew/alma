package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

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
