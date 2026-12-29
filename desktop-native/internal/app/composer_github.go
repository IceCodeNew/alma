package app

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/daemon"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/lazyre"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type githubPicker struct {
	key, query, repo, parent string
	repos                    []string
	list                     ui.ListState
	pres                     presence
	ctx                      context.Context
	cancel                   context.CancelFunc
	loading, busy            bool
	loadErr, err             string
}

func (w *cmpWsState) closeGitHub() {
	if w.clone != nil {
		w.clone.cancel()
		w.clone = nil
	}
}

func (a *App) openGitHubPicker(key string) {
	w := a.cmpWs()
	w.closeGitHub()
	ctx, cancel := context.WithCancel(a.ctx)
	b := &githubPicker{key: key, loading: true, ctx: ctx, cancel: cancel}
	w.clone = b
	go func() {
		err := githubRepos(ctx, func(page []string) {
			a.update(func() { b.repos = append(b.repos, page...) })
		})
		a.update(func() {
			b.loading = false
			if err != nil {
				b.loadErr = i18n.T("workspace.githubLoadFailed", "Couldn’t load repositories. Check your connection and run gh auth status.")
			}
		})
	}()
}

func (a *App) githubDialog(c *ui.Context, p *theme.Palette) {
	w := a.cmp.ws
	if w == nil || w.clone == nil {
		return
	}
	b := w.clone
	if !b.busy && !a.cmpWsTargetVisible(b.key) {
		w.closeGitHub()
		return
	}
	T := i18n.T
	msgDialog(c, p, "github-picker", &b.pres, true, w.closeGitHub, 480, func() {
		g4DlgHeader(c, p, T("workspace.selectGitHub", "Select GitHub repository…"), "")
		ui.Column(c).Gap(sgStep10).Padding(0, sgStep16).Children(func() {
			if !b.busy {
				b.repositoryList(c, p)
				label := T("workspace.worktreesDirChoose", "Choose folder…")
				if g4Btn(c.Key("parent"), p, g4B{icon: luFolder, label: label, v: g4Outline}).AlignSelf(ui.Start).Clicked() {
					a.rcPickDirAt(b.parent, label, func(dir string) {
						a.update(func() { b.parent, b.err = dir, "" })
					}, nil)
				}
			}
			if b.parent != "" {
				path := cmp.Or(githubDestination(b.parent, b.repo), b.parent)
				g4Sm(c, path, p.Foreground).Font(theme.FontMono).FillWidth()
			}
			if msg := cmp.Or(b.err, b.loadErr); !b.busy && msg != "" {
				g4Sm(c, msg, p.Destructive).FillWidth()
			}
		})
		g4DlgFooter(c, func() {
			if g4Btn(c.Key("cancel"), p, g4B{v: g4Outline, label: T("common.cancel", "Cancel")}).Clicked() {
				w.closeGitHub()
			}
			label := m2If(b.busy, T("outputs.working", "Working…"), T("workspace.githubClone", "Clone"))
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
	b.busy, b.err = true, ""
	register := a.cmpWsRegister(b.ctx, b.key)
	flags, parent, repo := a.githubCloneFlags(), b.parent, b.repo
	go func() {
		err := cloneGitHub(b.ctx, parent, repo, flags)
		if err == nil {
			register(dir)
			return
		}
		a.update(func() {
			b.busy, w.picking = false, false
			switch {
			case errors.Is(err, errGitHubIncomplete):
				b.err = i18n.T("workspace.githubIncomplete", "Incomplete clone. Your files are still there. Move the folder or choose another parent folder to retry.")
				if b.ctx.Err() != nil {
					a.pushToast(toastError, b.err, dir)
				}
			case errors.Is(err, os.ErrExist):
				b.err = i18n.T("fileExplorer.newFileDialog.exists", `"{{name}}" already exists.`, "name", filepath.Base(dir))
			default:
				b.err = i18n.T("workspace.githubCloneFailed", "Clone failed. Check Git access and the destination folder.")
			}
		})
	}()
}

func (b *githubPicker) repositoryList(c *ui.Context, p *theme.Palette) {
	label := i18n.T("projectCard.picker.search", "Search…")
	in := g4Input(c.Key("query"), p, &b.query, label).Label(label).FillWidth()
	if in.Changed() {
		b.list, b.repo = ui.ListState{}, ""
	}
	matches := hdsFilterDirs(b.repos, b.query)
	if in.Submitted() && len(matches) > 0 {
		b.repo = matches[0]
	}
	ui.Column(c).Height(180).Border(1, p.Border).Radius(radiusMd).Padding(3.25).Children(func() {
		if len(matches) == 0 {
			if b.loading || (b.loadErr == "" && b.err == "") {
				status := m2If(b.loading, i18n.T("common.loading", "Loading…"), i18n.T("projectCard.picker.empty", "No matches"))
				g4Sm(c, status, p.MutedForeground).Padding(6.5)
			}
			return
		}
		ui.List(c.Key("repos"), &b.list, len(matches), func(i int) {
			repo := matches[i]
			row := outPickItem(c.Key(repo), p, func() {
				ui.Icon(c, luGitBranch).Size(13, 13).TextColor(p.MutedForeground)
			}, repo, b.repo == repo)
			if row.Clicked() {
				b.repo, b.err = repo, ""
			}
		}).Fill()
	})
}

// Finder may omit the directories needed by both gh and Git’s credential helper.
func githubCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return cmd
	}
	home, _ := os.UserHomeDir()
	path := daemon.MergePath(runtime.GOOS, home, os.Getenv("PATH"))
	if errors.Is(cmd.Err, exec.ErrNotFound) {
		for _, dir := range filepath.SplitList(path) {
			if filepath.IsAbs(dir) {
				if bin, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
					cmd = exec.CommandContext(ctx, bin, args...)
					break
				}
			}
		}
	}
	cmd.Env = append(os.Environ(), "PATH="+path)
	return cmd
}

func githubRepos(ctx context.Context, add func([]string)) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := githubCommand(ctx, "gh", "api", "--hostname", "github.com", "--paginate",
		"user/repos?per_page=100&sort=pushed", "--jq", "map(.full_name) | @tsv")
	gd1HideConsole(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	scan := bufio.NewScanner(out)
	for scan.Scan() {
		page := strings.Split(scan.Text(), "\t")
		add(slices.DeleteFunc(page, invalidGitHubRepo))
	}
	if scan.Err() != nil {
		cancel()
	}
	return errors.Join(scan.Err(), cmd.Wait())
}

var githubFullName = lazyre.New(`^[a-zA-Z0-9][a-zA-Z0-9_-]*/[a-zA-Z0-9_.-]+$`)

// Only a GitHub owner/name can contribute a path component.
func invalidGitHubRepo(repo string) bool {
	_, name, _ := strings.Cut(repo, "/")
	return !githubFullName.MatchString(repo) || !filepath.IsLocal(name) || strings.HasSuffix(name, ".") || strings.EqualFold(name, ".git")
}

func githubDestination(parent, repo string) string {
	if !filepath.IsAbs(parent) || invalidGitHubRepo(repo) {
		return ""
	}
	return filepath.Join(parent, filepath.Base(repo))
}

func (a *App) githubCloneFlags() []string {
	s := settingsWindow{local: a.settingsTree}
	// --depth implies --single-branch unless explicitly overridden.
	flags := []string{m2If(s.on("git.cloneSingleBranch"), "--single-branch", "--no-single-branch")}
	depth := chatNum(&s, "git.cloneDepth", -1)
	if depth < 0 || depth > maxCloneDepth || depth != float64(int(depth)) {
		depth = settingsDefaults["git.cloneDepth"].(float64)
	}
	if depth > 0 {
		flags = append(flags, "--depth", strconv.Itoa(int(depth)))
	}
	if s.on("git.cloneRecurseSubmodules") {
		flags = append(flags, "--recurse-submodules")
	}
	return flags
}

var errGitHubIncomplete = errors.New("incomplete GitHub checkout")

func cloneGitHub(ctx context.Context, parent, repo string, flags []string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	dir := githubDestination(parent, repo)
	if dir == "" {
		return os.ErrInvalid
	}
	// Reserve the destination even if an existing folder would be empty.
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	args := []string{"-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper=!gh auth git-credential", "clone"}
	args = append(args, flags...)
	args = append(args, "--", "https://github.com/"+repo+".git", dir)
	cmd := githubCommand(ctx, "git", args...)
	githubCloneProcessTree(cmd)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	err := cmd.Run()
	if err != nil {
		if info, e := os.Lstat(dir); e == nil && info.IsDir() {
			if e := os.Remove(dir); e != nil && !errors.Is(e, os.ErrNotExist) {
				return errors.Join(errGitHubIncomplete, err)
			}
		}
	}
	return err
}
