package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func openArtGitConflicts(t *testing.T, list func(w http.ResponseWriter, next bool)) *artGReposRig {
	t.Helper()
	fxWithLang(t, "en")
	var continued atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if q.URL.Path == "/api/threads" {
			io.WriteString(w, `[{"id":"t1","title":"Hello","workspaceId":"w1"}]`)
			return
		}
		_, op, _ := strings.Cut(q.URL.Path, "/api/workspaces/w1")
		switch q.Method + " " + strings.TrimPrefix(op, "/git/") {
		case "GET ":
			io.WriteString(w, `{"id":"w1","isWorktree":true,"worktreeBranch":"topic"}`)
		case "GET status":
			io.WriteString(w, `{"isGitRepo":true,"branch":"topic"}`)
		case "GET rebase/status":
			io.WriteString(w, `{"inProgress":true,"progress":{"current":1,"total":2}}`)
		case "GET conflicts":
			list(w, continued.Load() >= 2)
		case "POST conflicts/resolve-all-ai":
			io.WriteString(w, `{"results":[{"filePath":"notes.txt","resolvedContent":"both","explanation":"Kept both.","confidence":"high"}]}`)
		case "POST rebase/continue":
			if continued.Add(1) == 1 {
				io.WriteString(w, `{"success":false,"hasMoreConflicts":false,"error":"the commit hook said no"}`)
			} else {
				io.WriteString(w, `{"success":false,"hasMoreConflicts":true}`)
			}
		case "GET rebase":
			http.NotFound(w, q) // the server only starts a rebase there
		default:
			io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	// Queue HTTP replies before the first frame, as the window does.
	a, _ := liveApp()
	posted := make(chan func(), 64)
	a.post = func(fn func()) { posted <- fn }
	a.postQuiet = a.post
	r := &artGReposRig{artGMany: &artGMany{a: a}}
	r.tt = ui.NewTester(func(c *ui.Context) {
		for len(posted) > 0 {
			(<-posted)()
		}
		a.View(c)
	}, 1300, 800)
	a.client = api.NewClient(srv.URL)
	r.s = a.artS()
	r.s.wsID, r.s.threadID = "w1", a.current
	r.s.setGitRepo("w1", "")
	a.artOpen(artTabCommit)
	return r
}

// A stopped rebase shows the files the server lists as conflicted. AI can
// resolve them from there, and the rebase goes on, or says why it can't.
func TestArtGitListsConflicts(t *testing.T) {
	t.Run("two commits", func(t *testing.T) { testArtGitListsConflicts(t, 0) })
	t.Run("retry first list", func(t *testing.T) { testArtGitListsConflicts(t, 1) })
	t.Run("retry next list", func(t *testing.T) { testArtGitListsConflicts(t, 2) })
}

func testArtGitListsConflicts(t *testing.T, failAt int32) {
	var lists atomic.Int32
	r := openArtGitConflicts(t, func(w http.ResponseWriter, next bool) {
		switch {
		case lists.Add(1) == failAt:
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":"could not read the index"}`)
		case next:
			io.WriteString(w, `{"conflicts":[{"path":"draft.txt","oursContent":"one\n","theirsContent":"two\n","conflictMarkers":"<<<<<<< HEAD\none\n=======\ntwo\n>>>>>>> topic\n"}]}`)
		default:
			io.WriteString(w, `{"conflicts":[{"path":"notes.txt","oursContent":"ours\n","theirsContent":"theirs\n","baseContent":"base\n","conflictMarkers":"<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> topic\n"}]}`)
		}
	})
	retry := func() {
		t.Helper()
		r.until(t, "the list error and Retry", func() bool {
			if r.tt.HasText("No conflicts to resolve") || r.tt.HasText("notes.txt") && !r.tt.HasText("high") {
				t.Fatalf("failed list shows empty or stale files: %q", r.tt.Texts())
			}
			return r.tt.HasText("Conflicts") && r.tt.HasText("Failed to load file changes") && r.tt.HasText("Retry")
		})
		r.frames(8)
		if got := lists.Load(); got != failAt {
			t.Fatalf("%d list requests before Retry, want %d", got, failAt)
		}
		for _, text := range []string{"No conflicts to resolve", "Continue", "1 conflict(s)", "notes.txt", "high", "Kept both.", "the commit hook said no"} {
			if r.tt.HasText(text) {
				t.Fatalf("list error still shows %q: %q", text, r.tt.Texts())
			}
		}
		r.shot(t, "conflicts-load-failed")
		if err := r.tt.Click("Retry"); err != nil {
			t.Fatal(err)
		}
	}
	if failAt == 1 {
		retry()
	}
	r.until(t, "the conflict", func() bool {
		if r.tt.HasText("No conflicts to resolve") {
			t.Fatal("it says there are no conflicts")
		}
		return r.tt.HasText("notes.txt") && r.tt.HasText("1 conflict(s)") && !r.tt.HasText("Retry")
	})
	r.shot(t, "conflicts-listed")

	if err := r.tt.Click("Resolve All with AI"); err != nil {
		t.Fatal(err)
	}
	r.until(t, "the resolution", func() bool { return r.tt.HasText("high") })
	r.shot(t, "conflicts-resolved")
	if err := r.tt.Click("notes.txt"); err != nil {
		t.Fatal(err)
	}
	r.until(t, "the explanation", func() bool { return r.tt.HasText("Kept both.") })

	if err := r.tt.Click("Continue Rebase"); err != nil {
		t.Fatal(err)
	}
	r.until(t, "git's reason", func() bool { return r.tt.HasText("the commit hook said no") })
	if !r.tt.HasText("notes.txt") || !r.tt.HasText("high") || !r.tt.HasText("Kept both.") {
		t.Fatalf("failed continue lost the resolution: %q", r.tt.Texts())
	}
	if err := r.tt.Click("Continue Rebase"); err != nil {
		t.Fatal(err)
	}
	if failAt == 2 {
		retry()
	}
	r.until(t, "the next commit's conflict", func() bool {
		if r.tt.HasText("No conflicts to resolve") || r.tt.HasText("notes.txt") && !r.tt.HasText("high") {
			t.Fatalf("next commit shows empty or stale files: %q", r.tt.Texts())
		}
		return r.tt.HasText("draft.txt") && r.tt.HasText("1 conflict(s)") && !r.tt.HasText("notes.txt") &&
			!r.tt.HasText("high") && !r.tt.HasText("Kept both.") && !r.tt.HasText("the commit hook said no") && !r.tt.HasText("Retry")
	})
}

func TestArtGitEmptyConflicts(t *testing.T) {
	r := openArtGitConflicts(t, func(w http.ResponseWriter, next bool) {
		io.WriteString(w, `{"conflicts":[]}`)
	})
	r.until(t, "the empty list", func() bool { return r.tt.HasText("No conflicts to resolve") })
	if !r.tt.HasText("Continue") || r.tt.HasText("Retry") || r.tt.HasText("Failed to load file changes") {
		t.Fatalf("empty list: %q", r.tt.Texts())
	}
}
