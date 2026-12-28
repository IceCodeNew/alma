package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestUx34SideCommand(t *testing.T) {
	for in, want := range map[string]string{
		"/side":               "",
		"/side why is this?":  "why is this?",
		"  /SIDE  ok\nmore  ": "ok\nmore",
		"/btw what's this?":   "what's this?",
		"/BTW":                "",
	} {
		if q, ok := ux34SideCommand(in); !ok || q != want {
			t.Errorf("%q: got %q %v, want %q", in, q, ok, want)
		}
	}
	for _, in := range []string{"/sidebar", "ask /side", "/sides x", "/btwx", "by the way /btw", ""} {
		if _, ok := ux34SideCommand(in); ok {
			t.Errorf("%q read as /side", in)
		}
	}
}

func ux34Msg(id, role, text string) api.Message {
	m := api.Message{ID: id}
	m.Message.Role = role
	if text != "" {
		m.Message.Parts = []api.Part{{Type: "text", Text: text}}
	}
	return m
}

func TestUx34Transcript(t *testing.T) {
	text, q, last := ux34Transcript([]api.Message{
		ux34Msg("u1", "user", " what is X? "),
		ux34Msg("a1", "assistant", "X is Y."),
		ux34Msg("a2", "assistant", ""),
	})
	if text != "User: what is X?\n\nAssistant: X is Y." || q != "what is X?" || last != "a1" {
		t.Fatalf("got %q %q %q", text, q, last)
	}
	if text, _, _ := ux34Transcript(nil); text != "" {
		t.Fatalf("empty: %q", text)
	}
}

func TestUx34AddedAndNesting(t *testing.T) {
	ux34Sides = map[string]*ux34Side{"side": {Parent: "main", Base: 2}}
	defer func() { ux34Sides = nil }()
	a := &App{states: map[string]*threadState{}}
	a.states["side"] = &threadState{id: "side", data: &api.ThreadWithMessages{Messages: []api.Message{
		ux34Msg("u0", "user", "hi"), ux34Msg("a0", "assistant", "hello"),
	}}}
	if got := a.ux34Added("side"); len(got) != 0 {
		t.Fatalf("copied history counted as added: %d", len(got))
	}
	d := a.states["side"].data
	d.Messages = append(d.Messages, ux34Msg("u1", "user", "aside?"))
	if got := a.ux34Added("side"); len(got) != 1 || got[0].ID != "u1" {
		t.Fatalf("added: %+v", got)
	}
	if a.ux34Added("main") != nil || ux34Of("main") != nil || ux34Of("side") == nil {
		t.Fatal("main thread read as a side chat")
	}
}

func TestUx34DockOpensBlankWithoutWorkspace(t *testing.T) {
	ux34Sides = map[string]*ux34Side{}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	a.post = func(func()) {}
	tt := ui.NewTester(a.View, 1400, 820)
	frames := func(n int) {
		for range n {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
		}
	}
	frames(2)

	a.ux34Open("t1", "")
	frames(8)
	s := a.artS()
	if !s.open || s.tab != artTabSideChat {
		t.Fatalf("dock open=%v tab=%q, want open %q", s.open, s.tab, artTabSideChat)
	}
	if got := a.ux34ActiveSide("t1"); got != "" {
		t.Fatalf("expected blank side chat without backend thread, got %q", got)
	}
	if !tt.HasText("Ask follow-up questions here without interrupting the main chat") {
		t.Fatalf("blank side chat empty state not rendered: %q", tt.Texts())
	}
	a.ux34Toggle("t1")
	frames(2)
	if s.open {
		t.Fatal("ux34Toggle did not close the open Side chat dock tab")
	}
}

func TestUx34DockSelectionStacksQuoteChipsAndClears(t *testing.T) {
	ux34Sides = map[string]*ux34Side{}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	a.post = func(func()) {}
	a.handleEvent(ev("message_added", mustMsg("u1", "user", "Why is wrangler secret list slow?", 0)))
	a.handleEvent(ev("message_added", mustMsg("a1", "assistant", "It pages through every secret over the API.", 1)))
	tt := ui.NewTester(a.View, 1400, 820)
	frames := func(n int) {
		for range n {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
		}
	}
	frames(2)

	ts := a.state("t1")
	a.ux34AskSelectionCite(ts, "t1", "a1", "every secret over the API", nil)
	frames(8)
	draftKey := ux34DraftKey("t1")
	if a.draft[draftKey] != "" {
		t.Fatalf("draft should not contain raw quote text, got %q", a.draft[draftKey])
	}
	if !tt.HasText("1 selected snippet") {
		t.Fatalf("expected 1 selected snippet pill: %q", tt.Texts())
	}

	// Stacking a second selection updates the chip count; duplicate is ignored.
	a.ux34AskSelectionCite(ts, "t1", "u1", "wrangler secret list", nil)
	a.ux34AskSelectionCite(ts, "t1", "u1", "wrangler secret list", nil)
	frames(4)
	if !tt.HasText("2 selected snippets") {
		t.Fatalf("expected 2 selected snippets pill: %q", tt.Texts())
	}
	if got := len(a.n3aS().pending[draftKey].allCites()); got != 2 {
		t.Fatalf("pending cites = %d, want 2", got)
	}

	// Clicking the pill expands both quote cards.
	if err := tt.Click("2 selected snippets"); err != nil {
		t.Fatalf("click snippet pill: %v", err)
	}
	frames(4)
	if !tt.HasText("every secret over the API") || !tt.HasText("wrangler secret list") {
		t.Fatalf("expanded quote cards missing: %q", tt.Texts())
	}

	// Clicking Clear removes all pending snippets.
	if err := tt.Click("Clear selected snippets"); err != nil {
		t.Fatalf("click clear snippets: %v", err)
	}
	frames(4)
	if a.n3aS().pending[draftKey] != nil {
		t.Fatalf("expected pending snippets cleared, got %+v", a.n3aS().pending[draftKey])
	}
	if tt.HasText("2 selected snippets") || tt.HasText("1 selected snippet") {
		t.Fatalf("snippet pill remained after clear: %q", tt.Texts())
	}
}

func TestUx34DockShowsOnlyAddedTurnsAndNewBlankResets(t *testing.T) {
	ux34Sides = map[string]*ux34Side{"side": {Parent: "t1", Base: 2}}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	a.post = func(func()) {}
	a.handleEvent(ev("message_added", mustMsg("u1", "user", "Why is wrangler secret list slow?", 0)))
	a.handleEvent(ev("message_added", mustMsg("a1", "assistant", "It pages through every secret over the API.", 1)))
	side := api.Thread{ID: "side", Title: "Side chat · Hello", UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	a.threads = append(a.threads, side)
	msgs := []api.Message{
		mustMsg("s-u1", "user", "Why is wrangler secret list slow?", 0),
		mustMsg("s-a1", "assistant", "It pages through every secret over the API.", 1),
		mustMsg("s-u2", "user", "Can I cache the list?", 2),
		mustMsg("s-a2", "assistant", "Yes, keep it in a local file for an hour.", 3),
	}
	for i := range msgs {
		msgs[i].ThreadID = "side"
	}
	a.state("side").data = &api.ThreadWithMessages{Thread: side, Messages: msgs}
	tt := ui.NewTester(a.View, 1400, 820)
	for range 2 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	a.ux34SetActiveSide("t1", "side")
	a.artOpen(artTabSideChat)
	for range 12 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	// The copied base history is NOT duplicated in the dock Side chat tab:
	// it appears once (main pane only), while the side chat's own reply shows in the dock.
	if hits := tt.FindAll("It pages through every secret over the API."); len(hits) != 1 {
		t.Fatalf("copied base message rendered %d times, want 1 (main pane only)", len(hits))
	}
	if !tt.HasText("Yes, keep it in a local file for an hour.") {
		t.Fatalf("side chat's own answer missing in dock: %q", tt.Texts())
	}
	if !tt.HasText("Bring back") {
		t.Fatalf("Bring back button missing in dock sub-header: %q", tt.Texts())
	}
	if tt.HasText("Follow bottom") {
		t.Fatalf("spurious Follow bottom button shown in short dock side chat: %q", tt.Texts())
	}

	// Clicking New side chat resets the dock to a fresh blank session.
	if err := tt.Click("New side chat"); err != nil {
		t.Fatalf("click New side chat: %v", err)
	}
	for range 6 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	if got := a.ux34ActiveSide("t1"); got != "" {
		t.Fatalf("active side chat after New side chat = %q, want empty", got)
	}
	if !tt.HasText("Ask follow-up questions here without interrupting the main chat") {
		t.Fatalf("expected blank empty state after New side chat: %q", tt.Texts())
	}

	// No nesting: routing into the side chat thread hides the Side chat dock tab.
	a.current = "side"
	a.ux34DockFrame()
	for _, tab := range a.artS().tabs() {
		if tab.id == artTabSideChat {
			t.Fatal("Side chat dock tab should be hidden when viewing a side chat thread")
		}
	}
}

func TestUx34DockSubmitBlankBranchesLazilyWithCites(t *testing.T) {
	ux34Sides = map[string]*ux34Side{}
	defer func() {
		ux34Sides = nil
		clear(ux34Busy)
	}()
	var branchCalls atomic.Int32
	var patchedModel atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/threads/t1/branch":
			branchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "side-new",
				"title": "Side chat · Hello",
				"model": "p:m1",
				"messages": []map[string]any{
					{"id": "c-u1", "threadId": "side-new", "message": map[string]any{"id": "c-u1", "role": "user", "parts": []map[string]any{{"type": "text", "text": "hi"}}}},
					{"id": "c-a1", "threadId": "side-new", "message": map[string]any{"id": "c-a1", "role": "assistant", "parts": []map[string]any{{"type": "text", "text": "hello"}}}},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/threads/side-new":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if m, _ := body["model"].(string); m != "" {
				patchedModel.Store(m)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              "side-new",
				"title":           "Side chat · Hello",
				"model":           "p:m2",
				"reasoningEffort": "high",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/threads":
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, _ := liveApp()
	a.client = api.NewClient(srv.URL)
	a.socket = &api.Socket{} // non-nil so ux34SubmitBlank passes connection check
	var postMu sync.Mutex
	var capturedAdded []api.Message
	captured := false
	done := make(chan struct{}, 16)
	a.post = func(fn func()) {
		postMu.Lock()
		fn()
		if !captured && a.ux34ActiveSide("t1") == "side-new" && !ux34Busy["t1"] {
			capturedAdded = append([]api.Message(nil), a.ux34Added("side-new")...)
			captured = true
		}
		postMu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
	}
	a.models = []api.Model{{ProviderID: "p", ID: "m1"}, {ProviderID: "p", ID: "m2"}}
	a.state("t1").data.Model = "p:m1"
	a.handleEvent(ev("message_added", mustMsg("u1", "user", "hi", 0)))
	a.handleEvent(ev("message_added", mustMsg("a1", "assistant", "hello", 1)))

	// Opening Side chat and quoting text does NOT call /branch yet.
	a.ux34Open("t1", "")
	a.ux34AskSelectionCite(a.state("t1"), "t1", "a1", "hello", nil)
	if branchCalls.Load() != 0 {
		t.Fatalf("expected 0 branch calls before submit, got %d", branchCalls.Load())
	}

	a.cmpInit()
	draftKey := ux34DraftKey("t1")
	a.setThreadModel(draftKey, "p:m2")
	a.cmpSetEffort(draftKey, "high")
	if got := a.pickModelFor(draftKey); got != "p:m2" {
		t.Fatalf("draft pickModelFor = %q, want p:m2", got)
	}

	if ok := a.cmpSubmit(draftKey, "Explain this"); !ok {
		t.Fatal("cmpSubmit on blank side chat returned false")
	}
	deadline := time.After(3 * time.Second)
	for {
		postMu.Lock()
		ok := captured
		active := a.ux34ActiveSide("t1")
		busy := ux34Busy["t1"]
		postMu.Unlock()
		if ok {
			break
		}
		select {
		case <-done:
		case <-deadline:
			t.Fatalf("timed out waiting for lazy branch submit (active=%q busy=%v)", active, busy)
		}
	}
	postMu.Lock()
	active := a.ux34ActiveSide("t1")
	sideRec := ux34Of("side-new")
	added := capturedAdded
	postMu.Unlock()
	if branchCalls.Load() != 1 {
		t.Fatalf("branchCalls = %d, want 1", branchCalls.Load())
	}
	if active != "side-new" {
		t.Fatalf("active side chat = %q, want side-new", active)
	}
	if sideRec == nil || sideRec.Parent != "t1" || sideRec.Base != 2 {
		t.Fatalf("ux34Of(side-new) = %+v, want Parent=t1 Base=2", sideRec)
	}
	if m, _ := patchedModel.Load().(string); m != "p:m2" {
		t.Fatalf("patched model = %q, want p:m2", m)
	}
	// Optimistic user turn added to side-new carries the quoted cite metadata.
	if len(added) != 1 {
		t.Fatalf("added messages on side-new = %d, want 1", len(added))
	}
	cites := msgCitesOf(&added[0])
	if len(cites) != 1 || cites[0].Text != "hello" || cites[0].MessageID != "a1" {
		t.Fatalf("sent side-chat message cites = %+v, want text=hello messageId=a1", cites)
	}
}

func TestUx34OpenSideFromSidebarStaysInDockWithoutParentHistory(t *testing.T) {
	ux34Sides = map[string]*ux34Side{"side": {Parent: "t1", Base: 2}}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	a.post = func(func()) {}
	now := time.Now().UTC().Format(time.RFC3339)
	other := api.Thread{ID: "t2", Title: "Other", UpdatedAt: now}
	side := api.Thread{ID: "side", Title: "Side chat · Hello", UpdatedAt: now}
	a.threads = append(a.threads, other, side)
	a.handleEvent(ev("message_added", mustMsg("u1", "user", "Main question?", 0)))
	a.handleEvent(ev("message_added", mustMsg("a1", "assistant", "Main answer from parent.", 1)))
	msgs := []api.Message{
		mustMsg("s-u1", "user", "Main question?", 0),
		mustMsg("s-a1", "assistant", "Main answer from parent.", 1),
		mustMsg("s-u2", "user", "Side follow-up?", 2),
		mustMsg("s-a2", "assistant", "Side answer only.", 3),
	}
	for i := range msgs {
		msgs[i].ThreadID = "side"
	}
	a.state("side").data = &api.ThreadWithMessages{Thread: side, Messages: msgs}

	// Start on another thread and click the side chat row from the sidebar.
	a.navigate("t2")
	tt := ui.NewTester(a.View, 1400, 820)
	frames := func(n int) {
		for range n {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
		}
	}
	frames(3)

	a.ux21OpenRow("side")
	frames(12)
	if a.current != "t1" {
		t.Fatalf("a.current = %q, want parent t1 (side chat must not hijack main pane)", a.current)
	}
	s := a.artS()
	if !s.open || s.tab != artTabSideChat {
		t.Fatalf("dock open=%v tab=%q, want open on %q", s.open, s.tab, artTabSideChat)
	}
	if got := a.ux34ActiveSide("t1"); got != "side" {
		t.Fatalf("ux34ActiveSide(t1) = %q, want side", got)
	}
	if hits := tt.FindAll("Main answer from parent."); len(hits) != 1 {
		t.Fatalf("parent history rendered %d times, want 1 (main pane only)", len(hits))
	}
	if !tt.HasText("Side answer only.") {
		t.Fatalf("side chat answer missing in dock: %q", tt.Texts())
	}

	// Windowed tail fetch: earlier > 0 adjusts skip count cleanly.
	ts := a.state("side")
	ts.lt.earlier = 1
	if got := ux34SkipCount(ts, 4); got != 1 {
		t.Fatalf("ux34SkipCount(earlier=1, Base=2) = %d, want 1", got)
	}
	ts.lt.earlier = 3
	if got := ux34SkipCount(ts, 4); got != 0 {
		t.Fatalf("ux34SkipCount(earlier=3, Base=2) = %d, want 0", got)
	}
	ts.lt.earlier = 0

	// Outputs icon consistency: dock/overflow menu matches top-bar cube icon.
	if outIPanel != cviPackage {
		t.Fatal("outIPanel should match top bar cviPackage cube icon")
	}
}

// A side question reads to answer and runs nothing: its sends are read-only,
// with only the reading tools and no MCP (Discord: xiaoyumuxi).
func TestUx34SideSendIsReadOnly(t *testing.T) {
	ux34Sides = map[string]*ux34Side{"side": {Parent: "main", Base: 2}}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	side := a.cmpPayload("side", nil, nil)
	if side["readOnly"] != true {
		t.Fatalf("side chat send not read-only: %v", side["readOnly"])
	}
	if b, _ := json.Marshal(side["tools"]); string(b) != `["Read","Grep","Glob"]` {
		t.Fatalf("side chat tools: %s", b)
	}
	if b, _ := json.Marshal(side["enabledMCPServerIds"]); string(b) != `[]` {
		t.Fatalf("side chat MCP: %s", b)
	}
	if main := a.cmpPayload("main", nil, nil); main["readOnly"] != nil {
		t.Fatalf("main thread send read-only: %v", main["readOnly"])
	}
}

// The side chat's "Can run commands" switch lifts the read-only gate for that
// side chat alone, and a blank one carries it onto the thread it becomes
// (Discord: xiaoyumuxi).
func TestUx34CanRunLiftsReadOnly(t *testing.T) {
	oldLocal := cvLocalPath
	local := filepath.Join(t.TempDir(), "local.json")
	cvLocalPath = func() string { return local }
	defer func() { cvLocalPath = oldLocal }()
	ux34Sides = map[string]*ux34Side{"side": {Parent: "main", Base: 2}, "other": {Parent: "main", Base: 2}}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	a.ux34SetCanRun("side", true)
	side := a.cmpPayload("side", nil, nil)
	if side["readOnly"] != nil {
		t.Fatalf("side chat with run on still read-only: %v", side["readOnly"])
	}
	if b, _ := json.Marshal(side["tools"]); string(b) == `["Read","Grep","Glob"]` {
		t.Fatalf("side chat with run on kept only reading tools")
	}
	if other := a.cmpPayload("other", nil, nil); other["readOnly"] != true {
		t.Fatalf("another side chat lost its read-only gate")
	}
	a.ux34SetCanRun("side", false)
	if again := a.cmpPayload("side", nil, nil); again["readOnly"] != true {
		t.Fatalf("switch off did not restore read-only")
	}
	draft := ux34DraftKey("main")
	if a.ux34CanRun(draft) {
		t.Fatal("blank side chat starts able to run")
	}
	a.ux34SetCanRun(draft, true)
	if !a.ux34CanRun(draft) || a.ux34CanRun(ux34DraftKey("elsewhere")) {
		t.Fatal("blank side chat switch not kept per draft")
	}
}

// The switch sits above the dock side chat's composer and flips the blank
// side chat it belongs to.
func TestUx34RunSwitchInDock(t *testing.T) {
	oldLocal := cvLocalPath
	local := filepath.Join(t.TempDir(), "local.json")
	cvLocalPath = func() string { return local }
	defer func() { cvLocalPath = oldLocal }()
	ux34Sides = map[string]*ux34Side{}
	defer func() { ux34Sides = nil }()
	a, tt := narrowApp(t, 1400, true)
	a.artS().tab = artTabSideChat
	for i := 0; i < 3; i++ {
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
	}
	artThumbShot(t, tt, "ux34-run-off")
	if err := tt.Click("Can run commands"); err != nil {
		t.Fatalf("%v; texts: %q", err, tt.Texts())
	}
	for i := 0; i < 3; i++ {
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
	}
	if !a.ux34CanRun(ux34DraftKey("t1")) {
		t.Fatal("clicking the switch did not let the blank side chat run")
	}
	artThumbShot(t, tt, "ux34-run-on")
}

// A side chat's own AskUserQuestion gets the decision card over its
// composer, as the main chat does (msgAboveComposer): the question, its
// options, Later/Next. Before, the dock's composer column stacked only the
// error banner and indicators, so the agent's question was a grey
// "Waiting for your answer…" block with nothing to answer.
func TestUx34DockShowsSideChatQuestionCard(t *testing.T) {
	ux34Sides = map[string]*ux34Side{"side": {Parent: "t1", Base: 0}}
	defer func() { ux34Sides = nil }()
	a, _ := liveApp()
	a.post = func(func()) {}
	side := api.Thread{ID: "side", Title: "Side chat · Hello", UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	a.threads = append(a.threads, side)
	msgs := []api.Message{mustMsg("s-u1", "user", "Which hooks should I install?", 0)}
	msgs[0].ThreadID = "side"
	a.state("side").data = &api.ThreadWithMessages{Thread: side, Messages: msgs}
	// The main thread has its own question: it must not leak into the dock.
	s := a.msgPending()
	s.questions = append(s.questions,
		api.QuestionRequest{RequestID: "q-main", ThreadID: "t1", Questions: []api.Question{{Question: "Main thread question?"}}},
		api.QuestionRequest{RequestID: "q-side", ThreadID: "side", Questions: []api.Question{{
			Question: "Which hooks should I install?",
			Options:  []api.QuestionOption{{Label: "Safety hooks"}, {Label: "Codex probe only"}},
		}}},
	)
	tt := ui.NewTester(a.View, 1400, 820)
	for range 2 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	a.ux34SetActiveSide("t1", "side")
	a.artOpen(artTabSideChat)
	for range 12 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	// One question: the last question's button reads Submit, not Next.
	for _, want := range []string{"Which hooks should I install?", "Safety hooks", "Codex probe only", "Later", "Submit"} {
		if !tt.HasText(want) {
			t.Fatalf("side chat question card lacks %q: %q", want, tt.Texts())
		}
	}
	// The main thread's own question shows once, in the main pane; the dock
	// stacks the side chat's, not it.
	if hits := tt.FindAll("Main thread question?"); len(hits) != 1 {
		t.Fatalf("main thread question rendered %d times, want 1 (main pane only)", len(hits))
	}
	if hits := tt.FindAll("Safety hooks"); len(hits) < 2 { // the option and its chip label
		t.Fatalf("side chat options rendered %d times: %q", len(hits), tt.Texts())
	}
	artThumbShot(t, tt, "ux34-side-chat-question-card")
	// Picking an option and submitting answers the side chat's request.
	if err := tt.Click("Safety hooks"); err != nil {
		t.Fatalf("click option: %v", err)
	}
	for range 3 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	if d := s.drafts["q-side"]; d == nil || len(d.sel) == 0 || len(d.sel[0]) != 1 || d.sel[0][0] != "Safety hooks" {
		t.Fatalf("option click did not reach the side chat's draft: %+v", d)
	}
	if d := s.drafts["q-main"]; d != nil && (len(d.sel) == 0 || len(d.sel[0]) != 0) {
		t.Fatalf("option click leaked into the main thread's draft: %+v", d)
	}
}
