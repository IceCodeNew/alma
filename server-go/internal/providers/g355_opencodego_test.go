package providers

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
)

// G355: OpenCode Go's model list is fetched in Go — the session and user
// agent headers, the catalog's protocol hints, limits and flags, the
// capability lookup by protocol, and the error answers.
func TestG355OpenCodeGoFetch(t *testing.T) {
	r := newRig(t)
	damaged := `,null,["x"],{"id":7}`
	r.up.handle = func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/go/v1/models" {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(`{"data":[` +
			`{"id":" kimi-k3 ","name":"Kimi K3","description":" Fast ","limit":{"context":262144,"output":0},"tool_call":true,"modalities":{"input":["text","image"]}},` +
			`{"id":"kimi-k3","name":"dup"},` +
			`{"id":"","model_id":"qwen3-max","display_name":"  ","reasoning":false},` +
			`{"modelId":"gpt-5.5","context_length":400000,"attachment":false,"capabilities":{"vision":true,"reasoning":true}},` +
			`{"id":"gemini-3-pro","provider":{"npm":"@AI-SDK/Anthropic"}},` +
			`{"id":"minimax-m3","api":{"url":"https://example.invalid/v1/chat/completions"}}` + damaged + `]}`))
	}
	r.insert(t, map[string]any{"id": "ocg", "type": "opencode-go", "apiKey": "ocg-k", "baseURL": r.url + "/go/v1//",
		"availableModels": `[{"id":"kimi-k3","name":"old","providerOptions":{"x":1}},{"id":"mine","isManual":true,"apiFormat":"anthropic"}]`})
	code, o := r.fetchModels(t, "ocg")
	if code != 200 || jsonx.MarshalString(o.Val("data")) != `["kimi-k3","qwen3-max","gpt-5.5","gemini-3-pro","minimax-m3","mine"]` {
		t.Fatalf("fetch: %d %s", code, jsonx.MarshalString(o))
	}
	if got := r.stored(t, "ocg"); strings.Contains(got, "qwen3-max") {
		t.Fatal("mixed preview replaced the stored list")
	}
	r.up.take()
	damaged = ""
	if code, _ := r.fetchModels(t, "ocg"); code != 200 {
		t.Fatal(code)
	}
	stored := r.stored(t, "ocg")
	for _, want := range []string{
		`{"id":"kimi-k3","name":"Kimi K3","description":"Fast","capabilities":{"auto":"custom:kimi-k3","streaming":true,"contextWindow":262144,"vision":true,"functionCalling":true},"apiFormat":"openai-chat","providerOptions":{"x":1}}`,
		`{"id":"qwen3-max","name":"qwen3-max","capabilities":{"auto":"anthropic:qwen3-max","streaming":true,"reasoning":false},"apiFormat":"anthropic"}`,
		`{"id":"gpt-5.5","name":"gpt-5.5","capabilities":{"auto":"custom:gpt-5.5","streaming":true,"contextWindow":400000,"vision":false,"reasoning":true},"apiFormat":"openai-responses"}`,
		`{"id":"gemini-3-pro","name":"gemini-3-pro","capabilities":{"auto":"anthropic:gemini-3-pro","streaming":true},"apiFormat":"anthropic"}`,
		`{"id":"minimax-m3","name":"minimax-m3","capabilities":{"auto":"custom:minimax-m3","streaming":true},"apiFormat":"openai-chat"}`,
	} {
		if !strings.Contains(stored, want) {
			t.Errorf("stored lacks %s in %s", want, stored)
		}
	}
	models := jsonx.MarshalString(o.Val("models"))
	for _, want := range []string{
		`{"id":"kimi-k3","name":"Kimi K3","description":"Fast","capabilities":{"auto":"custom:kimi-k3",`,
		`"autoDetectedCapabilities":{"auto":"anthropic:qwen3-max",`,
		`{"id":"mine","capabilities":{"auto":"anthropic:mine","merged":true},"autoDetectedCapabilities":{"auto":"anthropic:mine"},"isManual":true,"apiFormat":"anthropic"}`,
	} {
		if !strings.Contains(models, want) {
			t.Errorf("models lacks %s in %s", want, models)
		}
	}
	q := r.up.take()
	if len(q) != 1 {
		t.Fatalf("requests %d", len(q))
	}
	h := q[0].Header
	if h.Get("Authorization") != "Bearer ocg-k" || h.Get("X-Opencode-Session") != "alma-provider-models-ocg" || h.Get("User-Agent") != OpenCodeGoUserAgent {
		t.Fatalf("headers %v", h)
	}

	// A failed status: Node's message with the body as details.
	r.up.handle = func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte("no key"))
	}
	if code, o = r.fetchModels(t, "ocg"); code != 401 || o.Val("error") != "Failed to fetch OpenCode Go models: 401 Unauthorized" || o.Val("details") != "no key" {
		t.Fatalf("401: %d %s", code, jsonx.MarshalString(o))
	}
	// An empty or unknown catalog shape.
	for _, body := range []string{`{"models":[]}`, `{"data":{"id":"x"}}`, `[{"name":"no id"}]`} {
		r.up.handle = func(w http.ResponseWriter, req *http.Request) { w.Write([]byte(body)) }
		if code, o = r.fetchModels(t, "ocg"); code != 502 || o.Val("error") != "OpenCode Go returned an empty or unsupported model catalog" {
			t.Fatalf("%s: %d %s", body, code, jsonx.MarshalString(o))
		}
	}
	// A bare array and the models key are read too.
	for _, body := range []string{`[{"id":"glm-5"}]`, `{"models":[{"id":"glm-5"}]}`} {
		r.up.handle = func(w http.ResponseWriter, req *http.Request) { w.Write([]byte(body)) }
		// The short response must keep both the configured row and the manual one.
		if code, o = r.fetchModels(t, "ocg"); code != 200 || jsonx.MarshalString(o.Val("data")) != `["glm-5","kimi-k3","mine"]` ||
			!strings.Contains(r.stored(t, "ocg"), `"providerOptions":{"x":1}`) {
			t.Fatalf("%s: %d %s", body, code, jsonx.MarshalString(o))
		}
	}
	// Not JSON: the SyntaxError message is Node's.
	r.up.handle = func(w http.ResponseWriter, req *http.Request) { w.Write([]byte("<html>")) }
	if _, err := r.do(t, "POST", "/api/providers/ocg/models/fetch", ""); !errors.Is(err, httpx.ErrDefer) {
		t.Fatalf("html: %v", err)
	}
}

func TestG355OpenCodeGoBase(t *testing.T) {
	for in, want := range map[string]string{
		"":                                    OpenCodeGoBaseURL,
		"  ":                                  OpenCodeGoBaseURL,
		"https://opencode.ai/zen/go/v1/":      OpenCodeGoBaseURL,
		" https://opencode.ai/zen/v1":         OpenCodeGoBaseURL,
		"https://opencode.ai/inference/v1//":  OpenCodeGoBaseURL,
		"https://example.invalid/gateway/v1/": "https://example.invalid/gateway/v1",
	} {
		if got := OpenCodeGoBase(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	// toLowerCase turns a dotted capital I into two characters, so a hint
	// spelled with one never reads as anthropic.
	v, err := jsonx.Parse([]byte(`{"npm":"@ai-sdk/ANTHROP` + string(rune(0x130)) + `C"}`))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := jsonx.AsObject(v)
	if f := openCodeGoCatalogFormat("kimi-k3", m); f != "openai-chat" {
		t.Errorf("dotted I: %s", f)
	}
}

// G355: creating or updating an opencode-go provider resolves its URL.
func TestG355OpenCodeGoCreateUpdate(t *testing.T) {
	r := newRig(t)
	base := func(id string) any {
		var b any
		if err := r.db.QueryRow(`select base_url from providers where id = ?`, id).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	w, err := r.do(t, "POST", "/api/providers", `{"id":"o1","name":"Go","type":"opencode-go","apiKey":"k"}`)
	if err != nil || w.Code != 201 || base("o1") != OpenCodeGoBaseURL {
		t.Fatalf("create: %v %d %v", err, w.Code, base("o1"))
	}
	w, err = r.do(t, "POST", "/api/providers", `{"id":"o2","name":"Go","type":"opencode-go","apiKey":"k","baseURL":" https://example.invalid/v1/ "}`)
	if err != nil || w.Code != 201 || base("o2") != "https://example.invalid/v1" {
		t.Fatalf("create custom: %v %d %v", err, w.Code, base("o2"))
	}
	if _, err = r.do(t, "POST", "/api/providers", `{"id":"o3","name":"Go","type":"opencode-go","apiKey":"k","baseURL":0}`); !errors.Is(err, httpx.ErrDefer) {
		t.Fatalf("create 0: %v", err)
	}
	w, err = r.do(t, "PUT", "/api/providers/o2", `{"baseURL":"https://opencode.ai/zen/go/v1/"}`)
	if err != nil || w.Code != 200 || base("o2") != OpenCodeGoBaseURL || !strings.Contains(w.Body.String(), `"baseURL":"`+OpenCodeGoBaseURL+`"`) {
		t.Fatalf("update: %v %d %v %s", err, w.Code, base("o2"), w.Body.String())
	}
	w, err = r.do(t, "PUT", "/api/providers/o2", `{"baseURL":null}`)
	if err != nil || w.Code != 200 || base("o2") != OpenCodeGoBaseURL {
		t.Fatalf("update null: %v %d %v", err, w.Code, base("o2"))
	}
	if _, err = r.do(t, "PUT", "/api/providers/o2", `{"baseURL":false}`); !errors.Is(err, httpx.ErrDefer) {
		t.Fatalf("update false: %v", err)
	}
}
