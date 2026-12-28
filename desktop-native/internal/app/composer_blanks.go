package app

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type cmpBlank struct {
	start, end, cut int // rune offsets; skipping also removes a redundant space
	name            string
}

// Match saved prompts even in restored drafts, not arbitrary {{expressions}}.
func (a *App) cmpBlanksIn(text string) []cmpBlank {
	var blanks []cmpBlank
	pos, offset := 0, 0
	for _, m := range cmpSlotRe.FindAllStringIndex(text, -1) {
		tok := text[m[0]:m[1]]
		for _, pr := range a.cmp.prompts {
			if !strings.Contains(pr.Content, tok) {
				continue
			}
			start := pos + utf8.RuneCountInString(text[offset:m[0]])
			pos, offset = start+utf8.RuneCountInString(tok), m[1]
			b := cmpBlank{start, pos, pos, cmp.Or(strings.TrimSpace(tok[2:len(tok)-2]), tok)}
			if r, _ := utf8.DecodeLastRuneInString(text[:m[0]]); (start == 0 || unicode.IsSpace(r)) && strings.HasPrefix(text[offset:], " ") {
				b.cut++
			}
			blanks = append(blanks, b)
			break
		}
	}
	return blanks
}

func (a *App) cmpBlankFrom(text string, at int) (int, int) {
	for _, b := range a.cmpBlanksIn(text) {
		if b.start >= at {
			return b.start, b.end
		}
	}
	return at, at
}

func (a *App) cmpBlankKey(k ui.TextKey) bool {
	remove := (k.Key == ui.KeyBackspace || k.Key == ui.KeyDelete) && k.Mods == 0
	if !remove && (k.Key != ui.KeyTab || k.Mods&^ui.Shift != 0) {
		return false
	}
	start, end := k.Selection()
	blanks := a.cmpBlanksIn(k.Text())
	if k.Mods == ui.Shift {
		slices.Reverse(blanks)
	}
	for _, b := range blanks {
		if remove && b.start == start && b.end == end {
			k.ReplaceText(start, b.cut, "")
			k.Select(a.cmpBlankFrom(k.Text(), start))
			return true
		}
		if !remove && (k.Mods == ui.Shift && b.end <= start || k.Mods == 0 && b.start >= end) {
			k.Select(b.start, b.end)
			return true
		}
	}
	return false
}

func (a *App) cmpBlankBar(c *ui.Context, p *theme.Palette, key, text string) (skip cmpBlank) {
	blanks := a.cmpBlanksIn(text)
	if len(blanks) == 0 {
		return skip
	}
	ui.Row(c.Key("cmp-blanks")).Wrap().Gap(4.875).Padding(6.5, 9.75, 0, 9.75).AlignItems(ui.Center).Children(func() {
		x := ghostIcon{w: 16.25, radius: radiusSm, icon: 9.75, fg: p.MutedForeground, hoverFg: p.Foreground, hoverBg: p.Muted}
		for i, b := range blanks {
			cc := c.Key(i)
			ui.Row(cc).Radius(radiusMd).Background(p.Muted.Alpha(0.6)).Border(1, p.Border.Alpha(0.5)).AlignItems(ui.Center).MaxWidth(260).Children(func() {
				name := ui.ButtonBase(cc.Key("name")).Shrink(1).MinWidth(0).Padding(1.625, 3.25, 1.625, 6.5).
					Label(i18n.T("chat.blanks.fill", "Fill in {{name}}", "name", b.name))
				name.Children(func() {
					ui.Text(cc, b.name).FontSize(textXs).LineHeight(lhXs).TextColor(p.Foreground).MaxLines(1).Ellipsis("…")
				})
				if x.build(cc.Key("skip"), p, luX, i18n.T("chat.blanks.skip", "Skip {{name}}", "name", b.name)).Clicked() {
					skip = b
				} else if name.Clicked() {
					a.cmp.caret, a.cmp.caretEnd, a.cmp.caretKey, a.cmp.refFocus = b.start, b.end, key, &key
				}
			})
		}
		ui.Text(c.Key("hint"), i18n.T("chat.blanks.hint", "Tab next · ⌫ skip")).FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).MaxLines(1)
	})
	return skip
}
