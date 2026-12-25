package app

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type cmpBlank struct {
	start, end int
	name       string
}

// cmpBlanksIn returns remaining saved-prompt {{blanks}} in text (rune offsets).
func (a *App) cmpBlanksIn(text string) []cmpBlank {
	var out []cmpBlank
	for _, m := range cmpSlotRe.FindAllStringIndex(text, -1) {
		tok := text[m[0]:m[1]]
		if !slices.ContainsFunc(a.cmp.prompts, func(pr api.Prompt) bool { return strings.Contains(pr.Content, tok) }) {
			continue
		}
		start := utf8.RuneCountInString(text[:m[0]])
		out = append(out, cmpBlank{start, start + utf8.RuneCountInString(tok), cmp.Or(strings.TrimSpace(tok[2:len(tok)-2]), tok)})
	}
	return out
}

func cmpBlankFind(blanks []cmpBlank, at int, back bool) (cmpBlank, bool) {
	if back {
		for i := len(blanks) - 1; i >= 0; i-- {
			if blanks[i].end <= at {
				return blanks[i], true
			}
		}
		return cmpBlank{}, false
	}
	for _, b := range blanks {
		if b.start >= at {
			return b, true
		}
	}
	return cmpBlank{}, false
}

// cmpBlankCut returns the rune range to remove when skipping b, collapsing a duplicate space.
func cmpBlankCut(text string, b cmpBlank) (int, int) {
	head, rest := cmpSlashSplit(text, b.start)
	_, tail := cmpSlashSplit(rest, b.end-b.start)
	if r, _ := utf8.DecodeLastRuneInString(head); (head == "" || unicode.IsSpace(r)) && strings.HasPrefix(tail, " ") {
		return b.start, b.end + 1
	}
	return b.start, b.end
}

func (a *App) cmpBlankFrom(text string, at int) (int, int) {
	if b, ok := cmpBlankFind(a.cmpBlanksIn(text), at, false); ok {
		return b.start, b.end
	}
	return at, at
}

func (a *App) cmpBlankKey(k ui.TextKey) bool {
	blanks := a.cmpBlanksIn(k.Text())
	if len(blanks) == 0 {
		return false
	}
	st, en := k.Selection()
	switch {
	case k.Key == ui.KeyTab && k.Mods&^ui.Shift == 0:
		at := en
		if k.Mods == ui.Shift {
			at = st
		}
		b, ok := cmpBlankFind(blanks, at, k.Mods == ui.Shift)
		if !ok {
			return false
		}
		k.Select(b.start, b.end)
	case (k.Key == ui.KeyBackspace || k.Key == ui.KeyDelete) && k.Mods == 0:
		i := slices.IndexFunc(blanks, func(b cmpBlank) bool { return b.start == st && b.end == en })
		if i < 0 {
			return false
		}
		start, end := cmpBlankCut(k.Text(), blanks[i])
		k.ReplaceText(start, end, "")
		k.Select(a.cmpBlankFrom(k.Text(), start))
	default:
		return false
	}
	return true
}

// cmpBlankBar renders remaining blank chips above the composer and returns a clicked skip index or -1.
func (a *App) cmpBlankBar(c *ui.Context, p *theme.Palette, key, text string) int {
	skipped, blanks := -1, a.cmpBlanksIn(text)
	if len(blanks) == 0 {
		return skipped
	}
	ui.Row(c.Key("cmp-blanks")).Wrap().Gap(4.875).Padding(6.5, 9.75, 0, 9.75).AlignItems(ui.Center).Children(func() {
		x := ghostIcon{w: 16.25, radius: radiusSm, icon: 9.75, fg: p.MutedForeground, hoverFg: p.Foreground, hoverBg: p.Muted}
		for i, b := range blanks {
			cc, pick, skip := c.Key(i), false, false
			ui.Row(cc).Radius(radiusMd).Background(p.Muted.Alpha(0.6)).Border(1, p.Border.Alpha(0.5)).AlignItems(ui.Center).MaxWidth(260).Children(func() {
				name := ui.ButtonBase(cc.Key("name")).Shrink(1).MinWidth(0).Padding(1.625, 3.25, 1.625, 6.5).Label(i18n.T("chat.blanks.fill", "Fill in {{name}}", "name", b.name))
				name.Children(func() {
					ui.Text(cc, b.name).FontSize(textXs).LineHeight(lhXs).TextColor(p.Foreground).MaxLines(1).Ellipsis("…")
				})
				pick = name.Clicked()
				skip = x.build(cc.Key("skip"), p, luX, i18n.T("chat.blanks.skip", "Skip {{name}}", "name", b.name)).Clicked()
			})
			if skip {
				skipped = i
			} else if pick {
				a.cmp.caret, a.cmp.caretEnd, a.cmp.caretKey, a.cmp.refFocus = b.start, b.end, key, &key
			}
		}
		ui.Text(c.Key("hint"), i18n.T("chat.blanks.hint", "Tab next · ⌫ skip")).FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).MaxLines(1)
	})
	return skipped
}

func (a *App) cmpBlankSkip(ta ui.Element, text *string, i int) {
	if blanks := a.cmpBlanksIn(*text); i >= 0 && i < len(blanks) {
		start, end := cmpBlankCut(*text, blanks[i])
		ta.ReplaceText(start, end, "").Focus().SetTextSelection(a.cmpBlankFrom(*text, start))
	}
}
