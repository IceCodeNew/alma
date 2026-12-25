package ui

import (
	"testing"
	"time"
)

func TestPaintReplaceAndUndoScope(t *testing.T) {
	eq := func(got, want any) {
		t.Helper()
		if got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	var e Element
	for _, fn := range []func(*Painter) float32{e.PaintKeyframes("k", []Keyframe{{Value: 1}}), e.PaintLoop("k", time.Second, Linear), e.PaintSpin("k", time.Second)} {
		eq(fn != nil && fn(nil) == 0, true)
	}
	s, cut := "", false
	tt := NewTester(func(c *Context) {
		in := TextAreaBase(c, &s).Width(300).AutoFocus().OnTextKey(func(k TextKey) bool {
			if k.Key != KeyF2 {
				return false
			}
			k.ReplaceText(1, 3, "")
			k.Select(0, 1)
			return true
		})
		if cut {
			cut = false
			in.ReplaceText(1, 3, "").SetTextSelection(0, 1)
		}
	}, 400, 200)
	tt.Type("abcd")
	tt.SetPaced(true)
	tt.Key(0, KeyF2)
	tt.Type("X")
	tt.SetPaced(false)
	tt.Frame()
	for _, want := range []string{"Xd", "ad"} {
		eq(s, want)
		tt.Command("undo")
	}
	eq(s, "abcd")
	cut = true
	tt.Frame()
	eq(s, "ad")
	tt.Command("undo")
	eq(s, "abcd")
	shown, texts := 0, [2]string{"", "other"}
	tt = NewTester(func(c *Context) {
		TextAreaBase(c, &texts[shown]).Width(300).AutoFocus().UndoScope([]string{"a", "b"}[shown])
	}, 400, 200)
	tt.Type("secret")
	shown = 1
	tt.Frame()
	tt.Command("undo")
	eq(texts, [2]string{"secret", "other"})
	tt.Command("selectAll")
	tt.Type("mine")
	tt.Command("undo")
	eq(texts[1], "other")
	tt.Command("redo")
	eq(texts[1], "mine")
	text, key := "", "draft"
	tt = NewTester(func(c *Context) { TextAreaBase(c, &text).Width(300).AutoFocus().UndoScope(key) }, 400, 200)
	tt.Type("hi ")
	tt.Compose("ni", 2)
	key = "thread"
	tt.Frame()
	tt.Key(0, KeyEnter)
	eq(text, "hi ni")
	tt.Command("undo")
	tt.Command("undo")
	eq(text, "hi ")
}
