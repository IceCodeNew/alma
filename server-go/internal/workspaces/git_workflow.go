package workspaces

// Resolve the global Git settings against the workspace's repository.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/server-go/internal/gitprefs"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/lazyre"
)

// Git and gh may quote the remote URL in a failure message.
var gitURLCredentials = lazyre.New(`://[^\s/]+@`)

func withoutCredentials(msg string) string {
	return gitURLCredentials.ReplaceAllString(msg, "://")
}

// storedPrefs reads the settings when a git command first needs them, once:
// a request sees one set of them, and most requests need none.
func storedPrefs(ctx context.Context, db *sql.DB) func() gitprefs.Prefs {
	return sync.OnceValue(func() gitprefs.Prefs { return gitprefs.Stored(ctx, db) })
}

func (g *git) settings() gitprefs.Prefs {
	if g.prefs == nil {
		return gitprefs.Prefs{}
	}
	return g.prefs()
}

// remoteOr is the remote setting where the repository has that remote, else
// def.
func (g *git) remoteOr(def string) string {
	if want := g.settings().Remote; want != "" {
		if r, err := g.defaultRemote(); err == nil && r == want {
			return want
		}
	}
	return def
}

// Git's push remote takes precedence even without an Alma preference. Keep
// the PR route's historical origin fallback when neither names a remote.
func prRemote(ctx context.Context, db *sql.DB, dir, branch string) (string, error) {
	g := &git{cwd: dir, prefs: storedPrefs(ctx, db)}
	own, err := g.pushRemote("refs/heads/" + branch)
	switch {
	case err != nil:
		return "", err
	case own == "":
		return g.remoteOr("origin"), nil
	case !gitprefs.ValidName(own) && !pushURL.MatchString(own):
		return "", errUnknownRemote
	}
	return own, nil
}

// settingBase is the ref the base branch setting names here.
func (g *git) settingBase(remote string) string {
	return g.baseRef(remote, g.settings().BaseBranch)
}

// baseRef is the ref a base branch names here: remote's branch, else a
// branch, tag or commit of this computer's. "" is no base branch, HEAD, or
// one this repository doesn't have.
func (g *git) baseRef(remote, base string) string {
	switch {
	case base == "" || strings.EqualFold(base, "HEAD") || strings.HasPrefix(base, "-"):
		return ""
	case remote != "" && g.refExists("refs/remotes/"+remote+"/"+base):
		return remote + "/" + base
	case g.refExists(base):
		return base
	}
	return ""
}

// rebaseBase is what a rebase that names no target goes onto with the base
// branch setting on: the project's own base branch, else the setting's. ""
// (always, with the setting off) is the remote's default branch.
func (g *git) rebaseBase(ctx context.Context, db *sql.DB, ws *workspace, remote string) string {
	if g.settings().BaseBranch == "" {
		return ""
	}
	if own := projectBase(ctx, db, ws); own != "" {
		return g.baseRef(remote, own)
	}
	return g.settingBase(remote)
}

// projectBase is the base branch the workspace's project names itself; a
// worktree's project is its parent.
func projectBase(ctx context.Context, db *sql.DB, ws *workspace) string {
	if id := ws.ParentID(); id != "" {
		if parent, err := byID(ctx, db, id); err == nil && parent != nil {
			ws = parent
		}
	}
	return strings.TrimSpace(ws.str("autoWorktreeBaseBranch"))
}

// newBranch is a branch name Alma made up as this repository takes it: with
// the prefix setting, unless a branch is named like one of the prefix's
// folders and git has no room for another below it.
func (g *git) newBranch(name string) string {
	p := g.settings()
	for _, f := range p.PrefixFolders() {
		if g.refExists("refs/heads/" + f) {
			log.Printf("[Git] Branch %q is in the way of the prefix %q, naming the new branch %q", f, p.BranchPrefix, name)
			return name
		}
	}
	return p.Branch(name)
}

// GeneratedBranch is newBranch for the repository at dir, for the other
// packages that make branches (swarm).
func GeneratedBranch(ctx context.Context, db *sql.DB, dir, name string) string {
	return (&git{cwd: dir, prefs: storedPrefs(ctx, db)}).newBranch(name)
}

// currentBranchRef is "" on a detached HEAD (exit 1). A lookup that failed is
// an error: the branch may well be there.
func (g *git) currentBranchRef() (string, error) {
	out, err := g.runAllowed([]int{0, 1}, 3*time.Second, "symbolic-ref", "--quiet", "HEAD")
	ref := strings.TrimRight(out, "\r\n")
	if err != nil || !strings.HasPrefix(ref, "refs/heads/") {
		return "", err
	}
	return ref, nil
}

// pushRemote is the branch's own remote; "" without one. One git process reads
// all of it: the Git panel asks for the status every few seconds. Git prints
// the keys in lowercase except for the branch name, and of several values the
// last one counts.
func (g *git) pushRemote(ref string) (string, error) {
	branch := "branch." + strings.TrimPrefix(ref, "refs/heads/")
	// Exit 1 means unset. Other errors must not redirect a push to a fallback.
	out, err := g.runAllowed([]int{0, 1}, 3*time.Second, "config", "-z", "--get-regexp",
		`^(remote\.pushdefault|`+regexp.QuoteMeta(branch)+`\.(pushremote|merge|remote))$`)
	if err != nil {
		return "", err
	}
	config := map[string]string{}
	for entry := range strings.SplitSeq(out, "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		config[key] = jsonx.TrimJS(value)
	}
	remote := cmp.Or(config[branch+".pushremote"], config["remote.pushdefault"])
	if remote == "" && config[branch+".merge"] == ref && config[branch+".remote"] != "." {
		remote = config[branch+".remote"]
	}
	return remote, optionLike(remote)
}

// The message leaves the value out: a URL can contain a token.
var errUnknownRemote = &gitError{"This repository does not have the remote to push to."}

var errTargetChanged = &gitError{"The push remote in the Git config changed, so nothing was pushed."}

// checkRemote fails unless the repository has a remote called name. Git takes
// any other push target for a path or a URL, and a config section can be named
// after a URL too.
func (g *git) checkRemote(name string) error {
	rs, err := g.remotes()
	if err != nil {
		return err
	}
	if !gitprefs.ValidName(name) || !slices.ContainsFunc(rs, func(r any) bool { return r.(*jsonx.Object).Val("name") == name }) {
		return errUnknownRemote
	}
	return nil
}

// pushURL matches the URLs that Git's own config may name as a push remote: gh
// writes them when it checks out a pull request from a fork. A user name other
// than git, a password or a query can be a credential. It takes what
// PUSH_ADDRESS in electron/gitService.ts does; RE2 has no (?!-), and its \s is
// ASCII only.
var pushURL = lazyre.New(`(?i)^(?:(?:https://|ssh://git@)[a-z\d][a-z\d.-]*(?::\d+)?/|git@[a-z\d][a-z\d.-]*:)` +
	`[^-\p{Z}\x{FEFF}\p{Cc}@?#\\][^\p{Z}\x{FEFF}\p{Cc}@?#\\]*$`)

// targetID checks a push target from Git's config. The id is "" for a named
// remote. For a URL it is the SHA-256 a client gets instead of the URL.
func (g *git) targetID(target string) (string, error) {
	if !pushURL.MatchString(target) {
		return "", g.checkRemote(target)
	}
	sum := sha256.Sum256([]byte(target))
	return hex.EncodeToString(sum[:]), nil
}

// statusRemote is the remote whose tracking ref shows what Push published:
// the branch's own, else the default one. "" is none, or a branch that is
// pushed to a path or a URL, which has no tracking ref.
func (g *git) statusRemote(ref string) (string, error) {
	own, err := g.pushRemote(ref)
	if errors.Is(err, errSpawn) {
		return "", err
	}
	if err != nil || own == "" {
		return g.defaultRemote()
	}
	err = g.checkRemote(own)
	if errors.Is(err, errSpawn) {
		return "", err
	}
	if err != nil {
		return "", nil
	}
	return own, nil
}

// pushTarget is the remote the branch ref is pushed to: its own, else the
// selected one ("" in a repository without remotes). Only a branch without a
// remote of its own always gets its upstream set.
func (g *git) pushTarget(ref string) (remote string, setUpstream bool, err error) {
	if ref == "" {
		return "", false, &gitError{"No branch is checked out, so there is nothing to push."}
	}
	if remote, err = g.pushRemote(ref); err != nil || remote != "" {
		return remote, false, err
	}
	remote, err = g.selectRemote()
	return remote, true, err
}

// A new branch may track origin/main. Spell out both sides so that even
// push.default=upstream cannot publish the new branch to main.
func pushArgs(remote, ref string, setUpstream bool) []string {
	args := []string{"push"}
	if setUpstream {
		args = append(args, "-u")
	}
	return append(args, "--", remote, ref+":"+ref)
}

const commitPushTimeout = 45 * time.Second

// Never propagate a push error to the commit handler: it could replay a
// successful commit. Git's stderr can also contain credentials. err is a
// failed lookup of ref before the commit.
func (g *git) pushCommit(commit *jsonx.Object, ref string, err error) {
	commit.Set("pushed", false)
	now := ref
	if err == nil {
		now, err = g.currentBranchRef()
	}
	if err == nil && (ref == "" || ref != now) {
		commit.Set("pushError", "No branch is checked out or the branch changed during the commit.")
		return
	}
	var remote string
	var setUpstream bool
	if err == nil {
		remote, setUpstream, err = g.pushTarget(ref)
	}
	if err == nil && remote != "" {
		var id string
		if id, err = g.targetID(remote); err == nil {
			_, err = g.run(pushArgs(remote, ref, setUpstream)...)
			if err != nil && id != "" {
				commit.Set("pushTargetId", id)
			} else if err != nil {
				commit.Set("pushRemote", remote)
				commit.Set("pushSetUpstream", setUpstream)
			}
		}
	}
	if err != nil {
		commit.Set("pushError", "The commit was saved locally. Push failed.")
	} else if remote != "" {
		commit.Set("pushed", true)
	}
}

// retryArgs is the push that repeats a failed push after a commit. The client
// names the full ref of that branch and the remote it was for, so that neither
// a checkout nor changed settings send the commit elsewhere. For a URL it sends
// the id from the commit, and Git's config must still name that URL. A commit
// made without a remote has neither and goes where a push goes now.
func (g *git) retryArgs(remote, id, want string, setUpstream bool) ([]string, error) {
	ref, err := g.currentBranchRef()
	if err != nil {
		return nil, err
	}
	if want == "" || ref != want {
		return nil, &gitError{"The branch changed. Check out the branch with your commit, then push it."}
	}
	var now string
	if remote != "" {
		err = g.checkRemote(remote)
	} else if remote, _, err = g.pushTarget(ref); err == nil && remote != "" {
		now, err = g.targetID(remote)
	}
	switch {
	case err != nil:
		return nil, err
	case remote == "":
		return nil, &gitError{"This repository has no remote. Add one, then push again."}
	case now != id:
		return nil, errTargetChanged
	}
	return pushArgs(remote, ref, setUpstream), nil
}
