package app

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/lazyre"
)

// /user/repos includes collaborations and organization memberships, not
// just repositories owned by the account. Keep only names, never API bodies.
func githubRepos(ctx context.Context, add func([]string)) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--paginate",
		"user/repos?per_page=100&sort=pushed", "--jq", ".[].full_name")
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
	if err := cmd.Wait(); err != nil {
		return err
	}
	if len(page) > 0 {
		add(page)
	}
	return scan.Err()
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

func cloneGitHub(ctx context.Context, parent, repo string, flags []string) error {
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
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if err := cmd.Run(); err != nil {
		if info, e := os.Lstat(dir); e == nil && info.IsDir() {
			_ = os.Remove(dir)
		}
		return err
	}
	return nil
}
