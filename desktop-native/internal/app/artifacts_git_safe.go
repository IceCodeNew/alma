package app

// The Commit tab's error boundary. Lifesign (2026-11-21): clicking a file
// in the Commit tab closed Alma. Every path a click takes is covered by
// TestE2EArtifactsGitFileClicks, but a panic in a view the tests do not
// reach must not take the app down with it: like chatListSafe, the panic
// is logged with its stack to native.log and the tab goes back to the
// file list.

import (
	"fmt"
	"log"
	"runtime/debug"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// artGFailed is the last panic the tab recovered from, so that a panic
// every frame logs once.
var artGFailed string

// artGPanicHook, set by tests only, runs inside the boundary each frame.
var artGPanicHook func(s *artState)

func (a *App) artCommitTabSafe(c *ui.Context, p *theme.Palette, s *artState) {
	failed := false
	func() {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			failed = true
			st := &s.gitp
			msg := fmt.Sprint(r)
			if artGFailed != msg {
				artGFailed = msg
				sel := ""
				if st.selFile != nil {
					sel = st.selFile.Path
				}
				log.Printf("commit tab (file %q, commit %q): panic: %s\n%s", sel, st.selCommit, msg, debug.Stack())
				a.showError(i18n.T("artifactsUi.failedDiff", "Failed to load diff"))
			}
			// Back to the list: the view that failed is the one just opened.
			st.selFile, st.fileFor, st.selCommit = nil, "", ""
		}()
		if artGPanicHook != nil {
			artGPanicHook(s)
		}
		a.artCommitTab(c, p, s)
	}()
	if !failed {
		artGFailed = ""
		return
	}
	c.After(time.Millisecond) // the next frame draws the list
}

// artGWork runs a Commit-tab job off the UI thread; a panic there would
// end the process (no frame's recover reaches another goroutine), so it
// is logged and the job dropped.
func artGWork[T any](work func(c *api.Client, ws string) T, c *api.Client, ws string) (apply T) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("commit tab job: panic: %v\n%s", r, debug.Stack())
		}
	}()
	return work(c, ws)
}
