package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type githubPicker struct {
	key, query, repo, parent string
	repos                    []string
	list                     ui.ListState
	pres                     presence
	cancel                   context.CancelFunc
	loading, busy            bool
	err                      string
}

func (a *App) openGitHubPicker(key string) {
	ctx, cancel := context.WithCancel(a.ctx)
	b := &githubPicker{key: key, loading: true, cancel: cancel}
	a.cmpWs().clone = b
	go func() {
		defer cancel()
		err := githubRepos(ctx, func(page []string) {
			a.update(func() { b.repos = append(b.repos, page...) })
		})
		failed := err != nil && ctx.Err() == nil
		a.update(func() {
			b.loading = false
			if failed {
				b.err = i18n.T("workspace.githubLoadFailed", "Couldn’t load repositories. Check your connection and run gh auth status.")
			}
		})
	}()
}

func (a *App) githubDialog(c *ui.Context, p *theme.Palette, key string) {
	if a.cmp.ws == nil {
		return
	}
	w := a.cmp.ws
	b := w.clone
	if b == nil || b.key != key {
		return
	}
	closePicker := func() {
		b.cancel()
		if !b.busy {
			w.clone = nil
		}
	}
	T := i18n.T
	msgDialog(c, p, "github-picker", &b.pres, true, closePicker, 480, func() {
		g4DlgHeader(c, p, T("workspace.githubTitle", "Clone a GitHub repository"), "")
		ui.Column(c).Gap(sgStep10).Padding(0, sgStep16).Children(func() {
			if !b.busy {
				b.repositoryList(c, p)
				label := T("workspace.githubParent", "Choose parent folder…")
				if g4Btn(c.Key("parent"), p, g4B{icon: luFolder, label: label, v: g4Outline}).AlignSelf(ui.Start).Clicked() {
					a.rcPickDirAt(b.parent, label, func(dir string) {
						a.update(func() { b.parent, b.err = dir, "" })
					}, nil)
				}
			}
			if b.parent != "" {
				path := b.parent
				if b.repo != "" {
					path = githubDestination(b.parent, b.repo)
				}
				g4Sm(c, path, p.Foreground).Font(theme.FontMono).FillWidth()
			}
			if b.err != "" {
				g4Sm(c, b.err, p.Destructive).FillWidth()
			}
		})
		g4DlgFooter(c, func() {
			if g4Btn(c.Key("cancel"), p, g4B{v: g4Outline, label: T("common.cancel", "Cancel")}).Clicked() {
				closePicker()
			}
			label := T("workspace.githubClone", "Clone")
			if b.busy {
				label = T("workspace.githubCloning", "Cloning…")
			}
			dir := githubDestination(b.parent, b.repo)
			disabled := b.busy || dir == "" || a.client == nil || a.rcRemote() || webBuild
			if g4Btn(c.Key("clone"), p, g4B{v: g4Primary, label: label, disabled: disabled}).Clicked() && !disabled {
				a.startGitHubClone(b, dir)
			}
		})
	})
}

func (a *App) startGitHubClone(b *githubPicker, dir string) {
	w := a.cmpWs()
	b.cancel()
	b.busy, b.err = true, ""
	register := a.cmpWsRegister(b.key)
	flags, parent, repo := a.githubCloneFlags(), b.parent, b.repo
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Minute)
	b.cancel = cancel
	go func() {
		defer cancel()
		err := cloneGitHub(ctx, parent, repo, flags)
		if err == nil && ctx.Err() == nil {
			register(dir)
			return
		}
		cancelled := errors.Is(ctx.Err(), context.Canceled)
		a.update(func() {
			b.busy, w.picking = false, false
			if cancelled {
				w.clone = nil
				return
			}
			b.err = i18n.T("workspace.githubCloneFailed", "Clone failed. Check Git access and the destination folder.")
			if errors.Is(err, os.ErrExist) {
				b.err = i18n.T("workspace.githubExists", "This path already exists. Choose another parent folder.")
			}
		})
	}()
}

func (b *githubPicker) repositoryList(c *ui.Context, p *theme.Palette) {
	label := i18n.T("workspace.githubSearch", "Search repositories…")
	in := g4Input(c.Key("query"), p, &b.query, label).Label(label).FillWidth()
	if in.Changed() {
		b.list, b.repo = ui.ListState{}, ""
	}
	q := strings.ToLower(strings.TrimSpace(b.query))
	matches := b.repos
	if q != "" {
		matches = nil
		for _, repo := range b.repos {
			if strings.Contains(strings.ToLower(repo), q) {
				matches = append(matches, repo)
			}
		}
	}
	if in.Submitted() && len(matches) > 0 {
		b.repo = matches[0]
	}
	ui.Column(c).Height(180).Border(1, p.Border).Radius(radiusMd).Padding(3.25).Children(func() {
		if len(matches) == 0 {
			if b.loading {
				g4Sm(c, i18n.T("common.loading", "Loading…"), p.MutedForeground).Padding(6.5)
			} else if b.err == "" {
				g4Sm(c, i18n.T("workspace.githubEmpty", "No matching repositories"), p.MutedForeground).Padding(6.5)
			}
			return
		}
		ui.List(c.Key("repos"), &b.list, len(matches), func(i int) {
			repo := matches[i]
			row := ui.ButtonBase(c.Key(repo)).Label(repo).FillWidth().Height(28).Padding(0, 6.5).Gap(6.5).Radius(radiusSm).AlignItems(ui.Center)
			if row.Clicked() {
				b.repo, b.err = repo, ""
			}
			if b.repo == repo || row.Hovered() {
				row.Background(rowHover(p))
			}
			row.Children(func() {
				ui.Icon(c, luGitBranch).Size(13, 13).TextColor(p.MutedForeground)
				g4Sm(c, repo, p.Foreground).Grow(1).Shrink(1).MinWidth(0).MaxLines(1).Ellipsis("…")
				if b.repo == repo {
					ui.Icon(c, luCheck).Size(13, 13).TextColor(p.Primary)
				}
			})
		}).Fill()
	})
}
