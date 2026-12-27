package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// A stopped rebase shows the files the server lists as conflicted. AI can
// resolve them from there, and the rebase goes on, or says why it can't.
func TestArtGitListsConflicts(t *testing.T) {
	fxWithLang(t, "en")
	r := newArtGReposRig(t)
	continued := make(chan string, 2)
	continued <- `{"success":false,"hasMoreConflicts":false,"error":"the commit hook said no"}`
	continued <- `{"success":false,"hasMoreConflicts":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, op, _ := strings.Cut(q.URL.Path, "/api/workspaces/w1")
		switch q.Method + " " + strings.TrimPrefix(op, "/git/") {
		case "GET ":
			io.WriteString(w, `{"id":"w1","isWorktree":true,"worktreeBranch":"topic"}`)
		case "GET status":
			io.WriteString(w, `{"isGitRepo":true,"branch":"topic"}`)
		case "GET rebase/status":
			io.WriteString(w, `{"inProgress":true,"progress":{"current":1,"total":1}}`)
		case "GET conflicts":
			io.WriteString(w, `{"conflicts":[{"path":"notes.txt","oursContent":"ours\n","theirsContent":"theirs\n","baseContent":"base\n","conflictMarkers":"<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> topic\n"}]}`)
		case "POST conflicts/resolve-all-ai":
			io.WriteString(w, `{"results":[{"filePath":"notes.txt","resolvedContent":"both","explanation":"Kept both.","confidence":"high"}]}`)
		case "POST rebase/continue":
			io.WriteString(w, <-continued)
		case "GET rebase":
			http.NotFound(w, q) // the server only starts a rebase there
		default:
			io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	r.a.client = api.NewClient(srv.URL)

	r.a.artSetOpen(true)
	r.until(t, "the conflict", func() bool {
		if r.tt.HasText("No conflicts to resolve") {
			t.Fatal("it says there are no conflicts")
		}
		return r.tt.HasText("notes.txt") && r.tt.HasText("1 conflict(s)")
	})
	r.shot(t, "conflicts-listed")

	if err := r.tt.Click("Resolve All with AI"); err != nil {
		t.Fatal(err)
	}
	r.until(t, "the resolution", func() bool { return r.tt.HasText("high") })
	r.shot(t, "conflicts-resolved")

	if err := r.tt.Click("Continue Rebase"); err != nil {
		t.Fatal(err)
	}
	r.until(t, "git's reason", func() bool { return r.tt.HasText("the commit hook said no") })
	if err := r.tt.Click("Continue Rebase"); err != nil {
		t.Fatal(err)
	}
	r.until(t, "the next commit's conflict", func() bool {
		return r.tt.HasText("1 conflict(s)") && !r.tt.HasText("high") && !r.tt.HasText("the commit hook said no")
	})
}
