package app

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestSecretNameCanBeCopiedFromSelection(t *testing.T) {
	const name = "GH_TOKEN"
	a := &App{}
	p := theme.Light()
	st := &secSState{}
	tt := ui.NewTester(func(c *ui.Context) {
		a.secSRow(c, p, st, api.SecretMeta{Name: name})
	}, 640, 120)

	r, ok := tt.Find(name)
	if !ok {
		t.Fatalf("secret name is not rendered")
	}
	x, y := r.X+r.W/2, r.Y+r.H/2
	tt.ClickAt(x, y)
	tt.ClickAt(x, y)
	tt.Command("copy")
	if got := tt.Clipboard(); got != name {
		t.Fatalf("clipboard = %q, want %q", got, name)
	}
}
