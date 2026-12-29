package app

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/daemon"
	"github.com/yetone/alma/desktop-native/internal/lazyre"
)

// Attaching to an existing server can leave the desktop with Finder's short
// PATH. Resolve the command and Git's gh helper with the same search path.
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

// /user/repos includes collaborations and organization memberships, not
// just repositories owned by the account. Keep only names, never API bodies.
func githubRepos(ctx context.Context, add func([]string)) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := githubCommand(ctx, "gh", "api", "--hostname", "github.com", "--paginate",
		"user/repos?per_page=100&sort=pushed", "--jq", ".[].full_name")
	gd1HideConsole(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	scan := bufio.NewScanner(out)
	var page []string
	for scan.Scan() {
		if repo := scan.Text(); githubRepoName(repo) != "" {
			page = append(page, repo)
		}
		if len(page) == 100 {
			add(page)
			page = nil
		}
	}
	if scan.Err() != nil {
		cancel()
	}
	if len(page) > 0 {
		add(page)
	}
	return errors.Join(scan.Err(), cmd.Wait())
}

var githubFullName = lazyre.New(`^[a-zA-Z0-9][a-zA-Z0-9_-]*/[a-zA-Z0-9_.-]+$`)

// Only an owner/name from GitHub can supply the last path component.
// Never accept a URL, a path, or the search box contents as a remote.
func githubRepoName(repo string) string {
	_, name, _ := strings.Cut(repo, "/")
	if !githubFullName.MatchString(repo) || !filepath.IsLocal(name) || strings.HasSuffix(name, ".") || strings.EqualFold(name, ".git") {
		return ""
	}
	return name
}

func githubDestination(parent, repo string) string {
	name := githubRepoName(repo)
	if name == "" || !filepath.IsAbs(parent) {
		return ""
	}
	return filepath.Join(parent, name)
}

func (a *App) githubCloneFlags() []string {
	s := settingsWindow{local: a.settingsTree}
	flags := []string{"--single-branch"}
	if !s.on("git.cloneSingleBranch") {
		// --depth implies --single-branch unless explicitly overridden.
		flags[0] = "--no-single-branch"
	}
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
	// git clone accepts existing empty folders. Reserve the name instead,
	// and never recursively remove a failed checkout.
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	// Git invokes gh only for github.com. This process-local helper also
	// applies to nested submodules; no token goes into argv or .git/config.
	args := []string{"-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper=!gh auth git-credential", "clone"}
	args = append(args, flags...)
	args = append(args, "--", "https://github.com/"+repo+".git", dir)
	cmd := githubCommand(ctx, "git", args...)
	githubCloneProcessTree(cmd)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	if err := cmd.Run(); err != nil {
		if info, e := os.Lstat(dir); e == nil && info.IsDir() {
			if e := os.Remove(dir); e != nil && !errors.Is(e, os.ErrNotExist) {
				return errors.Join(errGitHubIncomplete, err)
			}
		}
		return err
	}
	return nil
}
