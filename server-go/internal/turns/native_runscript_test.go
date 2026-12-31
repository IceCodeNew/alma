package turns

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/ai/jsjson"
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
	if got := string(runScriptHardCap(ctx, "ok", "stdout")); got != `"ok"` || len(full) != 0 {
		t.Fatalf("short: %s full=%+v", got, full)
	}
	big := strings.Repeat("a", runScriptHardCapMax) + "tail"
	v, err := jsjson.Decode(runScriptHardCap(ctx, big, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	s := v.(string)
	if s != strings.Repeat("a", runScriptHardCapMax)+"\n...[run_script stdout hard-capped: 256004 chars]" || full["stdout"] != (fullOutput{shown: s, text: big}) {
		t.Fatalf("capped: …%q full=%+v", s[len(s)-120:], full["stdout"])
	}

	// The cut splits 😀: JS keeps its high surrogate, which only JSON can carry.
	delete(full, "stdout")
	split := strings.Repeat("a", runScriptHardCapMax-1) + "😀b"
	raw := runScriptHardCap(ctx, split, "stdout")
	want := `\ud83d` + "\\n...[run_script stdout hard-capped: 256002 chars]\""
	if !strings.HasSuffix(string(raw), want) || !hasSurrogateEscape(raw) || full["stdout"] != (fullOutput{text: split}) {
		t.Fatalf("split: …%s full=%+v", raw[len(raw)-80:], full["stdout"])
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

func TestNativeRunScriptArchiving(t *testing.T) {
	run := func(t *testing.T, stdout, stderr string) (*jsjson.Object, *fakeBridge, string) {
		t.Helper()
		tr, bunHost, _ := nodeLessRunScriptTurn(t)
		t.Setenv("ALMA_TOOL_APPROVAL", "auto")
		tr.p.NodeLess, tr.p.NativeTools.Overflow = false, true
		fb := newFakeBridge()
		tr.r.Bridge = ptcFakeBridge{fb}
		bunHost.out, bunHost.err = stdout, stderr
		out, handled, err := runScriptCall(tr)
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		obj, _ := out.(*jsjson.Object)
		return obj, fb, tr.p.OverflowDir
	}
	readArchive := func(t *testing.T, dir, prefix string) (string, string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), prefix) {
			t.Fatalf("expected 1 %s* archive: err=%v entries=%v", prefix, err, entries)
		}
		p := filepath.Join(dir, entries[0].Name())
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return p, string(b)
	}
	for _, tc := range []struct{ field, stdout, stderr, head, tail string }{
		{"stdout", "HEAD_MARK\n\x1b[32m" + strings.Repeat("m", 270_000) + "\x1b[0m\nTAIL_PAST_256K\n", "", "HEAD_MARK", "TAIL_PAST_256K"},
		{"stderr", "ok\n", "ERR_HEAD\n" + strings.Repeat("e", 270_000) + "\nERR_TAIL_PAST_256K\n", "ERR_HEAD", "ERR_TAIL_PAST_256K"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			obj, _, dir := run(t, tc.stdout, tc.stderr)
			got := obj.GetString(tc.field)
			p, saved := readArchive(t, dir, "run_script-"+tc.field+"-")
			for _, s := range []string{got, saved} {
				if !strings.Contains(s, tc.head) || !strings.Contains(s, tc.tail) || strings.Contains(s, "hard-capped") {
					t.Fatalf("%s head/tail/cap mismatch (len=%d)", tc.field, len(s))
				}
			}
			if want := "Full output (4 lines, " + strconv.Itoa(len(saved)) + " bytes) saved to " + p; !strings.Contains(got, want) {
				t.Fatalf("want %q in %q", want, got)
			}
		})
	}
	t.Run("surrogate_fallback", func(t *testing.T) {
		_, fb, _ := run(t, strings.Repeat("a", runScriptHardCapMax-1)+"😀TAIL_AFTER_EMOJI", "")
		if len(fb.toolResults) != 1 || fb.toolResults[0].Full["stdout"].Elided != 0 || !strings.HasSuffix(fb.toolResults[0].Full["stdout"].Text, "😀TAIL_AFTER_EMOJI") {
			t.Fatalf("bridge full stdout: %+v", fb.toolResults)
		}
	})
	t.Run("over_archive_limit", func(t *testing.T) {
		obj, _, dir := run(t, strings.Repeat("a", archiveOutputLimit+50_000), "")
		got := obj.GetString("stdout")
		if strings.Contains(got, "hard-capped") || strings.Contains(got, "Full output (") || !strings.Contains(got, "Output without 50000 characters of its middle") {
			t.Fatalf("unexpected stdout notice: %q", got)
		}
		if _, saved := readArchive(t, dir, "run_script-stdout-"); len(saved) >= archiveOutputLimit+1_000 {
			t.Fatalf("archive not bounded: %d bytes", len(saved))
		}
	})
}
