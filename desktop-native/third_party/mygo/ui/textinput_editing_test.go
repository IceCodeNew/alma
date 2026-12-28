package ui

import "testing"

func TestUndoScope(t *testing.T) {
	text, key := "", "draft"
	tt := NewTester(func(c *Context) {
		TextAreaBase(c, &text).AutoFocus().UndoScope(key)
	}, 400, 200)
	tt.Type("hi ")
	tt.Compose("ni", 2)
	key = "thread"
	tt.Frame()
	tt.Key(0, KeyEnter)
	if text != "hi ni" {
		t.Fatalf("composition lost on handoff: %q", text)
	}
	tt.Command("undo")
	tt.Command("undo")
	if text != "hi " {
		t.Fatalf("undo must stop before the handoff: %q", text)
	}
}
