package workspaces

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

func TestContainedPath(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "proj")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "proj-evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		target string
		ok     bool
	}{
		{"a.txt", true},
		{"sub/new/deep.txt", true},
		{".", true},
		{"../proj-evil", false},
		{"../proj-evil/x", false},
		{"../proj", true},
		{"sub/../../x", false},
	}
	for _, c := range cases {
		_, ok, unsure := containedPath(root, c.target, false, followAll)
		if unsure || ok != c.ok {
			t.Errorf("%q: ok=%v unsure=%v, want ok=%v", c.target, ok, unsure, c.ok)
		}
	}
	if _, ok, _ := containedPath(root, filepath.Join(base, "proj-evil"), true, followAll); ok {
		t.Error("absolute sibling-prefix path accepted")
	}
	if _, _, unsure := containedPath(root, "a\x00b", false, followAll); !unsure {
		t.Error("NUL not unsure")
	}
}

func TestContainedPathSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	base := t.TempDir()
	root := filepath.Join(base, "proj")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := containedPath(root, "link/x.txt", false, followAll); ok {
		t.Error("write through a link out of the workspace accepted")
	}
	if _, ok, _ := containedPath(root, "link", false, followAll); ok {
		t.Error("followAll accepted a leaf link out of the workspace")
	}
	if _, ok, _ := containedPath(root, "link", false, leafAsIs); !ok {
		t.Error("leafAsIs refused the link entry itself")
	}
	// A workspace reached through a link is still itself.
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if _, ok, unsure := containedPath(alias, "a/b.txt", false, followAll); !ok || unsure {
		t.Errorf("aliased root: ok=%v unsure=%v", ok, unsure)
	}
}

func TestWithin(t *testing.T) {
	sep := string(filepath.Separator)
	r := sep + "a" + sep + "proj"
	if !within(r, r) || !within(r, r+sep+"x") || within(r, r+"-evil") || within(r, sep+"a") {
		t.Fatal("within")
	}
}

func TestParseStatusLine(t *testing.T) {
	type want struct{ staged, unstaged string }
	cases := map[string]want{
		"# branch.oid abc": {},
		"? new file.txt":   {"", `{"path":"new file.txt","status":"untracked","staged":false}`},
		"! ignored":        {"", `{"path":"ignored","status":"ignored","staged":false}`},
		"1 M. N... 100644 100644 100644 a b src/x y.go":        {`{"path":"src/x y.go","status":"modified","staged":true}`, ""},
		"1 .D N... 100644 100644 000000 a b gone.txt":          {"", `{"path":"gone.txt","status":"deleted","staged":false}`},
		"1 AM N... 000000 100644 100644 0 b new.txt":           {`{"path":"new.txt","status":"added","staged":true}`, `{"path":"new.txt","status":"modified","staged":false}`},
		"2 R. N... 100644 100644 100644 a b R100 new\told":     {`{"path":"new","status":"renamed","staged":true,"originalPath":"old"}`, ""},
		"u UU N... 100644 100644 100644 100644 a b c both.txt": {"", `{"path":"both.txt","status":"conflicted","staged":false}`},
	}
	for line, w := range cases {
		s, u, err := parseStatusLine(line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		got := func(o *jsonx.Object) string {
			if o == nil {
				return ""
			}
			return jsonx.MarshalString(o)
		}
		if got(s) != w.staged || got(u) != w.unstaged {
			t.Errorf("%q: got %s | %s", line, got(s), got(u))
		}
	}
	if _, _, err := parseStatusLine("1"); err == nil {
		t.Error("short type-1 line parsed")
	}
}

func TestGitignoreBackfill(t *testing.T) {
	if _, ok := gitignoreBackfill("a/\nb\n", []string{"a", "b/"}, "# H"); ok {
		t.Error("nothing missing, yet a write")
	}
	got, _ := gitignoreBackfill("a", []string{"a", "c"}, "# H")
	if got != "a\n\n# H\nc\n" {
		t.Errorf("got %q", got)
	}
	got, _ = gitignoreBackfill("", []string{"c"}, "# H")
	if got != "# H\nc\n" {
		t.Errorf("got %q", got)
	}
	got, _ = gitignoreBackfill("a\n", []string{"c"}, "# H")
	if got != "a\n\n# H\nc\n" {
		t.Errorf("got %q", got)
	}
}

func TestJSHelpers(t *testing.T) {
	for in, want := range map[string]string{"50": "50", " 12abc": "12", "-3": "-3", "": "NaN", "x": "NaN", "1e5": "1"} {
		if got := jsNum(jsParseInt(in)); got != want {
			t.Errorf("parseInt(%q) = %s, want %s", in, got, want)
		}
	}
	if s, ok := sliceUTF16("ab😀c", 3); ok || s != "" {
		t.Errorf("split surrogate: %q %v", s, ok)
	}
	if s, ok := sliceUTF16("ab😀c", 4); !ok || s != "ab😀" {
		t.Errorf("slice: %q %v", s, ok)
	}
	if utf16Len("a😀") != 3 {
		t.Error("utf16Len")
	}
	if got := decodeUTF8([]byte("a\xffb\xe2\x82")); got != "a�b�" {
		t.Errorf("decodeUTF8 = %q", got)
	}
}

func TestNodeErr(t *testing.T) {
	err := &os.PathError{Op: "open", Path: "/x", Err: syscall.ENOENT}
	if got := nodeErr(err, "open", "/x"); got != "ENOENT: no such file or directory, open '/x'" {
		t.Errorf("got %q", got)
	}
	err2 := &os.LinkError{Op: "rename", Old: "/a", New: "/b", Err: syscall.EEXIST}
	if got := nodeErr(err2, "rename", "/a", "/b"); got != "EEXIST: file already exists, rename '/a' -> '/b'" {
		t.Errorf("got %q", got)
	}
}

func TestNodeDirname(t *testing.T) {
	sep := string(filepath.Separator)
	p := sep + "a" + sep + "b"
	if got := nodeDirname(p + sep); got != sep+"a" {
		t.Errorf("trailing sep: %q", got)
	}
	if got := nodeDirname(p); got != sep+"a" {
		t.Errorf("plain: %q", got)
	}
}

func TestOptionLike(t *testing.T) {
	if optionLike("origin", "main", "") != nil {
		t.Error("plain names refused")
	}
	err := optionLike("origin", "--upload-pack=touch /tmp/x")
	if err == nil || err.Error() != "Invalid git argument: --upload-pack=touch /tmp/x" {
		t.Errorf("got %v", err)
	}
}

// TestGitRunner drives the real git binary through the runner and parsers.
func TestGitRunner(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	g := &git{cwd: dir}
	if ok, err := g.isRepo(); err != nil || ok {
		t.Fatalf("isRepo before init: %v %v", ok, err)
	}
	if err := g.initRepo(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || string(b) != defaultGitignore {
		t.Fatalf(".gitignore: %v", err)
	}
	for _, kv := range [][2]string{{"user.email", "t@example.com"}, {"user.name", "T"}, {"commit.gpgsign", "false"}} {
		if _, err := g.run("config", kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a b.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := g.status()
	if err != nil {
		t.Fatal(err)
	}
	if un := st.Val("unstaged").([]any); len(un) != 2 { // .gitignore and "a b.txt"
		t.Fatalf("unstaged = %s", jsonx.MarshalString(un))
	}
	if err := gitStage(g, []string{"a b.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := gitUnstage(g, []string{"a b.txt"}); err != nil { // no HEAD: rm --cached
		t.Fatal(err)
	}
	if _, err := g.run("add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.run("commit", "-m", "first"); err != nil {
		t.Fatal(err)
	}
	log, err := g.log("1", "0")
	if err != nil || len(log) != 1 {
		t.Fatalf("log: %v %v", log, err)
	}
	c := log[0].(*jsonx.Object)
	if c.Val("message") != "first" || len(c.Val("parentHashes").([]any)) != 0 {
		t.Fatalf("commit = %s", jsonx.MarshalString(c))
	}
	d, err := g.commitDetail(c.Val("hash").(string))
	if err != nil {
		t.Fatal(err)
	}
	if st := d.Val("stats").(*jsonx.Object); st.Val("filesChanged") != float64(2) {
		t.Fatalf("stats = %s", jsonx.MarshalString(st))
	}
	if err := os.WriteFile(filepath.Join(dir, "a b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ds, err := g.diffStats()
	if err != nil || jsonx.MarshalString(ds) != `{"additions":1,"deletions":1,"filesChanged":1}` {
		t.Fatalf("diffStats = %v %v", ds, err)
	}
	diff, err := g.diff("a b.txt", false)
	if err != nil || !strings.Contains(diff, "+two") {
		t.Fatalf("diff = %q %v", diff, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diff, err = g.diff("new.txt", false) // untracked: diff --no-index
	if err != nil || !strings.Contains(diff, "+n") {
		t.Fatalf("untracked diff = %q %v", diff, err)
	}
	bs, err := g.branches()
	if err != nil || len(bs) != 1 || bs[0].(*jsonx.Object).Val("current") != true {
		t.Fatalf("branches = %v %v", bs, err)
	}
	wts, err := g.worktrees()
	if err != nil || len(wts) != 1 || wts[0].(*jsonx.Object).Val("isMain") != true {
		t.Fatalf("worktrees = %v %v", wts, err)
	}
	_, err = g.run("checkout", "no-such-branch")
	if err == nil || !strings.Contains(err.Error(), "no-such-branch") {
		t.Fatalf("failed checkout error = %v", err)
	}
	if _, err := g.runAllowed([]int{0}, 0, "rev-parse", "--verify", "nope^{commit}"); err == nil {
		t.Fatal("bad ref verified")
	}
	if in, progress := g.rebaseStatus(); in || progress != nil {
		t.Fatal("rebase in progress")
	}
	missing := &git{cwd: filepath.Join(dir, "missing")}
	if _, err := missing.run("status"); err == nil || err.Error() != "spawn git ENOENT" { // G448: Node's spawn error
		t.Fatalf("missing cwd: %v", err)
	}
}
