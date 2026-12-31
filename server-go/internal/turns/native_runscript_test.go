package turns

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/internal/bun"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/ptchost"
	"github.com/yetone/alma/server-go/internal/toolapproval"
)

func TestRunScriptCodePreview(t *testing.T) {
	short := strings.Repeat("a", 4000)
	if p, ok := runScriptCodePreview(short); !ok || p != short {
		t.Fatalf("4000 units: %q %v", p, ok)
	}
	long := strings.Repeat("a", 3999) + "€x"
	if p, ok := runScriptCodePreview(long); !ok || p != strings.Repeat("a", 3999)+"€\n…(truncated)" {
		t.Fatalf("cut after €: %q %v", p, ok)
	}
	// 😀 is two UTF-16 units: the cut at 4000 falls between them.
	split := strings.Repeat("a", 3999) + "😀x"
	if _, ok := runScriptCodePreview(split); ok {
		t.Fatal("a split surrogate pair must go to Node")
	}
	whole := strings.Repeat("a", 3998) + "😀x"
	if p, ok := runScriptCodePreview(whole); !ok || p != strings.Repeat("a", 3998)+"😀\n…(truncated)" {
		t.Fatalf("pair kept whole: %q %v", p, ok)
	}
}

func TestRunScriptDenialMessage(t *testing.T) {
	why, empty := "too risky", ""
	for _, c := range []struct {
		d    toolapproval.Decision
		want string
	}{
		{toolapproval.Decision{Reason: "aborted"}, "[run_script] Generation was stopped while waiting for approval."},
		{toolapproval.Decision{Reason: "timeout"}, "[run_script] Approval timed out with no response. Denied automatically."},
		{toolapproval.Decision{Reason: "rejected", DenyReason: &why}, "[run_script] Denied by user: too risky"},
		{toolapproval.Decision{Reason: "rejected", DenyReason: &empty}, "[run_script] Denied by user."},
		{toolapproval.Decision{Reason: "no-window"}, "[run_script] Denied by user."},
	} {
		if got := runScriptDenialMessage(c.d); got != c.want {
			t.Errorf("%+v: %q, want %q", c.d, got, c.want)
		}
	}
}

func TestRunScriptReadInput(t *testing.T) {
	in := jsjson.Obj("description", "d", "code", "x")
	r, ok := runScriptReadInput(in)
	if !ok || r.code != "x" || r.language != "typescript" || r.timeout != 120000 {
		t.Fatalf("defaults: %+v %v", r, ok)
	}
	r, ok = runScriptReadInput(jsjson.Obj("code", "x", "language", "javascript", "timeout_ms", float64(500)))
	if !ok || r.language != "javascript" || r.timeout != 500 {
		t.Fatalf("given: %+v %v", r, ok)
	}
	if _, ok := runScriptReadInput(jsjson.Obj("code", float64(1))); ok {
		t.Fatal("a non-string code must go to Node")
	}
}

func TestRunScriptHardCap(t *testing.T) {
	full := fullOutputs{}
	ctx := withFullOutputs(t.Context(), full)
	if got := string(runScriptHardCap(ctx, "ok", "stdout")); got != `"ok"` {
		t.Fatalf("short: %s", got)
	}
	if len(full) != 0 {
		t.Fatalf("short output should not register full: %+v", full)
	}
	big := strings.Repeat("a", runScriptHardCapMax) + "tail"
	v, err := jsjson.Decode(runScriptHardCap(ctx, big, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	s := v.(string)
	want := strings.Repeat("a", runScriptHardCapMax) + "\n...[run_script stdout hard-capped: 256004 chars]"
	if s != want {
		t.Fatalf("capped: …%q", s[len(s)-120:])
	}
	if fo, ok := full["stdout"]; !ok || fo.shown != s || fo.text != big || fo.elided != 0 {
		t.Fatalf("kept full stdout: ok=%v elided=%d len=%d", ok, fo.elided, len(fo.text))
	}

	// The cut splits 😀: JS keeps its high surrogate, which only JSON can carry,
	// while full still keeps the unclipped stream for Node's adoptFullOutput.
	splitFull := fullOutputs{}
	splitCtx := withFullOutputs(t.Context(), splitFull)
	split := strings.Repeat("a", runScriptHardCapMax-1) + "😀b"
	raw := runScriptHardCap(splitCtx, split, "stdout")
	wantSplit := `\ud83d` + "\\n...[run_script stdout hard-capped: 256002 chars]\""
	if !strings.HasSuffix(string(raw), wantSplit) || !hasSurrogateEscape(raw) {
		t.Fatalf("split: …%s", raw[len(raw)-80:])
	}
	if fo, ok := splitFull["stdout"]; !ok || fo.text != split || fo.elided != 0 {
		t.Fatalf("kept split full stdout: ok=%v elided=%d len=%d", ok, fo.elided, len(fo.text))
	}
}

func TestHasSurrogateEscape(t *testing.T) {
	for s, want := range map[string]bool{`"\ud83d"`: true, `"\uDFFF"`: true, `"é"`: false, `"😀"`: false, `""`: false} {
		if got := hasSurrogateEscape([]byte(s)); got != want {
			t.Errorf("%s: %v", s, got)
		}
	}
}

func TestRunScriptCleanProfile(t *testing.T) {
	c := &resultCleaner{tool: "run_script"}
	out := c.clean(jsjson.Obj("success", true, "stdout", strings.Repeat("x\n", 500)), "compact")
	if c.fallback {
		t.Fatal("run_script has a Go profile now")
	}
	if _, ok := out.(*jsjson.Object); !ok {
		t.Fatalf("clean: %T", out)
	}
}

type runScriptFallbackBridge struct {
	*fakeBridge
}

func (b *runScriptFallbackBridge) TurnPTC(context.Context, nodebridge.TurnPTCRequest) (*nodebridge.TurnPTCResponse, error) {
	return nil, nil
}

func newRealRunScriptTurn(t *testing.T) (*turn, *fakeBridge, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture uses /bin/sh")
	}
	t.Setenv("ALMA_TOOL_APPROVAL", "auto")
	dir := t.TempDir()
	fakeBun := filepath.Join(dir, "fake-bun.sh")
	script := "#!/bin/sh\nsed -n '/^#SH$/,$p' \"$2\" >\"$2.sh\"\nexec /bin/sh \"$2.sh\"\n"
	if err := os.WriteFile(fakeBun, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	overflowDir := t.TempDir()
	root := t.TempDir()
	fb := newFakeBridge()
	sb := &bun.Sandbox{BunPath: func(context.Context) (string, error) { return fakeBun, nil }}
	tr := &turn{
		ctx: t.Context(),
		r: &Runner{
			Bridge:    &runScriptFallbackBridge{fb},
			Approvals: &toolapproval.Dispatcher{},
			Bun:       func() BunHost { return sb },
			PTC:       ptchost.New(func() string { return "" }, "s", nil),
		},
		p: &nodebridge.TurnPrepareResponse{
			ThreadID:    "th-rs",
			TurnID:      "tu-rs",
			OverflowDir: overflowDir,
			NativeTools: &nodebridge.TurnNativeTools{
				Root:          root,
				TurnMCPDirect: nodebridge.TurnMCPDirect{Overflow: true, TimeoutMs: 60000, LongTimeoutMs: 600000, MaxTimeoutMs: 600000},
				RunScript: &nodebridge.TurnNativeRunScript{
					PTC: &nodebridge.TurnNativePTC{Preamble: "# pre", APIBaseURL: "http://127.0.0.1:1", AlmaBin: "/bin/alma", WorkingDirectory: root},
				},
			},
		},
	}
	return tr, fb, overflowDir
}

func TestNativeRunScriptOver256kArchivesOnceWithFullTail(t *testing.T) {
	tr, _, overflowDir := newRealRunScriptTurn(t)
	def := nodebridge.TurnTool{Name: "run_script", Native: &nodebridge.TurnNativeTool{Kind: "run_script"}}
	code := "#SH\nprintf 'HEAD_MARK\\n\\033[32m'\nhead -c 270000 /dev/zero | tr '\\0' m\nprintf '\\033[0m\\nTAIL_PAST_256K\\n'\n"
	out, handled, err := tr.execNative(def, jsjson.Obj("code", code), ai.ToolExecutionOptions{ToolCallID: "call-big", Ctx: t.Context()})
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	stdout := out.(*jsjson.Object).GetString("stdout")
	if !strings.Contains(stdout, "HEAD_MARK") || !strings.Contains(stdout, "TAIL_PAST_256K") {
		t.Fatalf("model stdout lost head or tail: %q", stdout)
	}
	if strings.Contains(stdout, "hard-capped") {
		t.Fatalf("unexpected hard-capped marker in compacted stdout: %q", stdout)
	}
	entries, err := os.ReadDir(overflowDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 archive file, got %d: %v", len(entries), entries)
	}
	saved, err := os.ReadFile(filepath.Join(overflowDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), "HEAD_MARK") || !strings.Contains(string(saved), "TAIL_PAST_256K") || strings.Contains(string(saved), "hard-capped") {
		t.Fatalf("archive did not hold the real full output (len=%d)", len(saved))
	}
	wantFull := "Full output (4 lines, " + strconv.Itoa(len(saved)) + " bytes) saved to " + filepath.Join(overflowDir, entries[0].Name())
	if !strings.Contains(stdout, wantFull) {
		t.Fatalf("marker mismatch: want %q in %q", wantFull, stdout)
	}
}

func TestNativeRunScriptStderrOver256kArchivesOnceWithFullTail(t *testing.T) {
	tr, _, overflowDir := newRealRunScriptTurn(t)
	def := nodebridge.TurnTool{Name: "run_script", Native: &nodebridge.TurnNativeTool{Kind: "run_script"}}
	code := "#SH\nprintf 'ok\\n'\n{\nprintf 'ERR_HEAD\\n'\nhead -c 270000 /dev/zero | tr '\\0' e\nprintf '\\nERR_TAIL_PAST_256K\\n'\n} >&2\n"
	out, handled, err := tr.execNative(def, jsjson.Obj("code", code), ai.ToolExecutionOptions{ToolCallID: "call-big-err", Ctx: t.Context()})
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	stderr := out.(*jsjson.Object).GetString("stderr")
	if !strings.Contains(stderr, "ERR_HEAD") || !strings.Contains(stderr, "ERR_TAIL_PAST_256K") {
		t.Fatalf("model stderr lost head or tail: %q", stderr)
	}
	if strings.Contains(stderr, "hard-capped") {
		t.Fatalf("unexpected hard-capped marker in compacted stderr: %q", stderr)
	}
	entries, err := os.ReadDir(overflowDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "run_script-stderr-") {
		t.Fatalf("expected 1 run_script-stderr archive, got %d: %v", len(entries), entries)
	}
	saved, err := os.ReadFile(filepath.Join(overflowDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), "ERR_HEAD") || !strings.Contains(string(saved), "ERR_TAIL_PAST_256K") || strings.Contains(string(saved), "hard-capped") {
		t.Fatalf("stderr archive did not hold full output (len=%d)", len(saved))
	}
}

func TestNativeRunScriptOver256kSendsFullToNodeOnSurrogateFallback(t *testing.T) {
	tr, fb, _ := newRealRunScriptTurn(t)
	def := nodebridge.TurnTool{Name: "run_script", Native: &nodebridge.TurnNativeTool{Kind: "run_script"}}
	// 255,999 'a's + 4-byte UTF-8 emoji (2 UTF-16 units) splits the surrogate pair at 256,000,
	// forcing runScriptRaw -> cleanJSONInNode.
	code := "#SH\nhead -c 255999 /dev/zero | tr '\\0' a\nprintf '\\360\\237\\230\\200TAIL_AFTER_EMOJI'\n"
	if _, handled, err := tr.execNative(def, jsjson.Obj("code", code), ai.ToolExecutionOptions{ToolCallID: "call-raw", Ctx: t.Context()}); err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if len(fb.toolResults) != 1 {
		t.Fatalf("expected 1 Node clean fallback, got %d", len(fb.toolResults))
	}
	full, ok := fb.toolResults[0].Full["stdout"]
	if !ok || full.Elided != 0 || !strings.HasSuffix(full.Text, "😀TAIL_AFTER_EMOJI") {
		t.Fatalf("expected full stdout on bridge fallback, got ok=%v elided=%d len=%d", ok, full.Elided, len(full.Text))
	}
}

func TestNativeRunScriptOverArchiveLimitReportsElided(t *testing.T) {
	tr, _, overflowDir := newRealRunScriptTurn(t)
	def := nodebridge.TurnTool{Name: "run_script", Native: &nodebridge.TurnNativeTool{Kind: "run_script"}}
	extra := 50_000
	code := "#SH\nhead -c " + strconv.Itoa(archiveOutputLimit+extra) + " /dev/zero | tr '\\0' a\n"
	out, handled, err := tr.execNative(def, jsjson.Obj("code", code), ai.ToolExecutionOptions{ToolCallID: "call-huge", Ctx: t.Context()})
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	stdout := out.(*jsjson.Object).GetString("stdout")
	if strings.Contains(stdout, "hard-capped") || strings.Contains(stdout, "Full output (") {
		t.Fatalf("unexpected full/hard-capped notice: %q", stdout)
	}
	wantElided := "Output without " + strconv.Itoa(extra) + " characters of its middle"
	if !strings.Contains(stdout, wantElided) {
		t.Fatalf("expected %q in %q", wantElided, stdout)
	}
	entries, err := os.ReadDir(overflowDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 archive file, got %d", len(entries))
	}
	st, err := os.Stat(filepath.Join(overflowDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() >= int64(archiveOutputLimit+1_000) {
		t.Fatalf("archive not bounded by archiveOutputLimit: %d bytes", st.Size())
	}
}
