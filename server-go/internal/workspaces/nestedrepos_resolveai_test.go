package workspaces

import (
	"path/filepath"
	"testing"

	"github.com/yetone/alma/server-go/internal/mockllm"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
)

func TestNestedRepoResolvesItsOwnConflictsWithAI(t *testing.T) {
	for _, c := range []struct{ route, body string }{
		{"resolve-ai", `{"filePath":"a.txt"}`},
		{"resolve-all-ai", `{}`},
	} {
		t.Run(c.route, func(t *testing.T) {
			outer := prCheckoutRepo(t)
			mpWrite(t, outer, "a.txt", "outer\n")
			sub := filepath.Join(outer, "sub")
			gitAt(t, outer, "init", "-b", "main", sub)
			commit := func(text string) {
				mpWrite(t, sub, "a.txt", text+"\n")
				gitAt(t, sub, "add", "a.txt")
				gitAt(t, sub, "commit", "-m", text)
			}
			commit("base")
			gitAt(t, sub, "switch", "-c", "theirs")
			commit("theirs")
			gitAt(t, sub, "switch", "main")
			commit("ours")
			if _, err := (&git{cwd: sub}).runAllowed([]int{1}, 0, "merge", "theirs"); err != nil {
				t.Fatalf("expected a merge conflict: %v", err)
			}

			s, llm := resolveAIService(t)
			addWS(t, s.DB(), "w", "p", outer, 0, nil, nil)
			r := router.New("")
			s.Register(r)
			llm.Enqueue(mockllm.Reply{Text: "merged\n"})
			routetest.Obj(t, r, "POST", workflowGit+"conflicts/"+c.route+"?repo=sub", c.body, 200)

			if got := mpRead(t, outer, "a.txt"); got != "outer\n" {
				t.Errorf("workspace a.txt = %q", got)
			}
			worktree := mpRead(t, sub, "a.txt")
			staged := gitAt(t, sub, "show", ":a.txt")
			if worktree != "merged" || staged != "merged" {
				t.Errorf("nested a.txt: worktree %q, staged %q", worktree, staged)
			}
		})
	}
}
