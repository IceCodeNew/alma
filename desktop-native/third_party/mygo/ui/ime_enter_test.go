package ui

import "testing"

// An Enter while an input method composes commits the candidate: a field
// does not submit and an area does not break the line. The next Enter does.
func TestImeEnter(t *testing.T) {
	var field, area, scope string
	submits := 0
	tt := NewTester(func(c *Context) {
		Column(c).Children(func() {
			in := TextInputBase(c.Key("f"), &field).Label("field").Width(200)
			if in.Submitted() {
				submits++
			}
			TextArea(c.Key("a"), &area).UndoScope(scope).Label("area").Width(200).Height(80)
		})
	}, 400, 300)
	tt.Frame()
	if err := tt.Click("field"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Compose("nihao", 5)
	tt.Frame()
	tt.Key(0, KeyEnter)
	tt.Frame()
	if submits != 0 || field != "nihao" {
		t.Fatalf("Enter while composing: %d submits, field %q", submits, field)
	}
	tt.Key(0, KeyEnter)
	tt.Frame()
	if submits != 1 {
		t.Fatalf("plain Enter: %d submits, want 1", submits)
	}

	if err := tt.Click("area"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Type("hi ")
	tt.Compose("ni", 2)
	scope = "thread"
	tt.Frame()
	tt.Key(0, KeyEnter)
	tt.Frame()
	if area != "hi ni" {
		t.Fatalf("area after composing Enter: %q", area)
	}
	tt.Key(0, KeyEnter)
	tt.Frame()
	if area != "hi ni\n" {
		t.Fatalf("area after plain Enter: %q", area)
	}
	for range 3 { // newline, composition, then the scope boundary
		tt.Command("undo")
	}
	if area != "hi " {
		t.Fatalf("undo after composing across scopes: %q", area)
	}
}
