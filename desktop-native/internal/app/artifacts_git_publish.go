package app

import "github.com/yetone/alma/desktop-native/internal/api"

// A host can have the same workspace IDs as the local server.
type artGPushKey struct {
	client   *api.Client
	ws, repo string
}

type artGPushState struct {
	pending             *artGUnpushed
	committing, pushing bool
}

func (s *artState) gitPushKey(a *App) artGPushKey {
	return artGPushKey{client: s.cl(a), ws: s.wsID, repo: s.gitp.repo}
}

func (s *artState) restoreGitPush(a *App) {
	st := &s.gitp
	if job := s.gitPushes[s.gitPushKey(a)]; job != nil {
		st.committing, st.pushBusy = job.committing, job.pushing
		st.unpushed = job.pending
		if job.pending != nil && (st.status == nil || artGStr(st.status.Branch) != job.pending.branch) {
			st.unpushed = nil
		}
	}
}

func (s *artState) clearGitPush(a *App) {
	s.gitp.unpushed = nil
	key := s.gitPushKey(a)
	if job := s.gitPushes[key]; job != nil && (job.committing || job.pushing) {
		job.pending = nil
	} else {
		delete(s.gitPushes, key)
	}
}

// A push can finish while its tab is closed. Only the retry survives a rebind,
// never the old draft or its errors.
func (a *App) artGPublish(s *artState, work func(*api.Client, string) func(*artGitState)) {
	key := s.gitPushKey(a)
	st := &s.gitp
	if key.client == nil || key.ws == "" {
		st.committing, st.pushBusy = false, false
		return
	}
	if s.gitPushes == nil {
		s.gitPushes = make(map[artGPushKey]*artGPushState)
	}
	job := &artGPushState{pending: st.unpushed, committing: st.committing, pushing: st.pushBusy}
	s.gitPushes[key] = job
	artGRun(a, s, work, func(apply func(*artGitState), current bool) {
		if s.gitPushes[key] != job {
			return
		}
		job.committing, job.pushing = false, false
		if !current {
			st = &artGitState{}
		}
		if apply != nil {
			st.unpushed = job.pending
			apply(st)
			job.pending = st.unpushed
		}
		if key == s.gitPushKey(a) && s.gitp.ws == key.ws {
			s.restoreGitPush(a)
			a.artGChanged(s)
		}
		if job.pending == nil {
			delete(s.gitPushes, key)
		}
	})
}

func (p *artGUnpushed) published(g *api.ArtGitStatus) bool {
	if p.targetID != "" || artGStr(g.Branch) != p.branch || g.Ahead != 0 {
		return false
	}
	if g.PushRemote != "" {
		return g.PushBranch == p.branch && (p.remote == "" || g.PushRemote == p.remote)
	}
	return p.remote == "" && artGStr(g.Upstream) != ""
}
