package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// Timeouts from MCPClientManager, in seconds (the error messages name them
// the way Node prints them). A hub that fronts hundreds of tools can take most
// of a minute to answer tools/list (X: @yulynnlynn, 535 tools, ~45s), so a list
// gets 120s; a dead server still fails. mcp.json can set it per server
// (startupTimeoutSec, or Codex's startup_timeout_sec), which then covers the
// connect handshake too.
const (
	stdioConnectTimeoutSec  = 60
	remoteConnectTimeoutSec = 30
	listTimeoutSec          = 120
	// Node's setTimeout fires at once past 2^31-1 ms; a day is more than
	// any server needs.
	maxStartupTimeoutSec = 24 * 60 * 60
	// A server whose cursors never end still stops being asked.
	maxListPages    = 1000
	toolCallTimeout = 10 * time.Minute
)

// startupTimeoutSec is mcpStartupTimeoutSec(config): the server's own
// startup timeout in seconds, when it sets a positive number.
func startupTimeoutSec(cfg *jsonx.Object) (float64, bool) {
	for _, k := range []string{"startupTimeoutSec", "startup_timeout_sec"} {
		if f, ok := cfg.Val(k).(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
			return math.Min(f, maxStartupTimeoutSec), true
		}
	}
	return 0, false
}

// listSecs is the time each list gets for the server with config cfg.
func listSecs(cfg *jsonx.Object) float64 {
	if s, ok := startupTimeoutSec(cfg); ok {
		return s
	}
	return listTimeoutSec
}

func secsDuration(secs float64) time.Duration {
	return time.Duration(secs * float64(time.Second))
}

// listAll is listMCPTools / listMCPResources / listMCPResourceTemplates:
// method's every page (nextCursor), within secs, as one {key: [...]} result
// for the parse functions. what names it in the timeout error.
func listAll(conn *rpc, method, key, what string, secs float64) (any, error) {
	d := secsDuration(secs)
	return race(d, what+" timeout after "+jsonx.FormatNumber(secs)+"s", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), d+time.Second)
		defer cancel()
		all := []any{}
		seen := map[string]bool{}
		var params *jsonx.Object
		for i := 0; i < maxListPages; i++ {
			res, err := conn.request(ctx, method, params, d+time.Second)
			if err != nil {
				return nil, err
			}
			items, err := listOf(res, key, true)
			if err != nil {
				return nil, err
			}
			all = append(all, items...)
			page, _ := jsonx.AsObject(res)
			nv, has := page.Get("nextCursor")
			if !has {
				break
			}
			next, isStr := nv.(string)
			if !isStr {
				return nil, errInvalidResult // the SDK's nextCursor is an optional string
			}
			if next == "" || seen[next] {
				break
			}
			seen[next] = true
			params = jsonx.NewObject()
			params.Set("cursor", next)
		}
		out := jsonx.NewObject()
		out.Set(key, all)
		return out, nil
	})
}

// Manager is MCPClientManager: the live connections to the servers in
// mcp.json. Its state is published to Node (which keeps a read-only copy
// for the AI tool set) before the Go routes see it.
type Manager struct {
	// ConfigPath is mcp.json (ConfigPath() when empty).
	ConfigPath string
	// HTTP carries the remote transports (the global fetch dispatcher).
	HTTP *http.Client
	// OAuth is the remote servers' auth provider (nil: none).
	OAuth OAuth
	// Poppy gives remote servers that a Personal Agent Protocol Company
	// lists its Session headers (nil: none).
	Poppy SessionSigner
	// Publish hands Node the state (mcp-state); nil in tests.
	Publish func(ctx context.Context, state *jsonx.Object) error
	// Emit hands Node a resources_changed / resource_updated event.
	Emit func(ctx context.Context, typ string, data *jsonx.Object) error
	// ProxyEnv is Settings → Network's proxy for a stdio server's
	// HTTP(S)_PROXY ("" or nil: none); its own env still wins.
	ProxyEnv func() string
	// NoProxyEnv is the NO_PROXY list paired with ProxyEnv (nil: local + private LAN defaults).
	NoProxyEnv func() string
	// Plugins adds the servers of installed Agent Plugins to mcp.json's
	// (agentplugins.Merge); nil: mcp.json's alone.
	Plugins func(servers *jsonx.Object) *jsonx.Object

	opMu        sync.Mutex // initialize / refresh / reconnect / stop
	initialized bool

	refMu   sync.Mutex
	pending *refreshCall // a refresh waiting for opMu, which later ones join

	mu      sync.Mutex
	servers []*server // Map insertion order
	seq     int64     // snapshot counter (Node keeps the newest it saw)

	pubMu sync.Mutex
	view  atomic.Pointer[Snapshot]
}

type refreshCall struct {
	done chan struct{}
	err  error
}

// server is MCPServerInstance.
type server struct {
	name        string
	conn        *rpc // nil for a placeholder
	config      *jsonx.Object
	stdio       bool
	connectSecs float64
	tools       []*jsonx.Object
	withOutput  map[string]bool // tools with an outputSchema
	resources   []*jsonx.Object
	templates   []*jsonx.Object
	subscribed  map[string]bool
	supportsSub bool
	initialized bool
	lastError   *string
	listSecs    float64 // each list's timeout (listSecs(config))

	contextMu    sync.Mutex
	contextConns map[contextConnKey]*rpc // one fixed-root stdio connection per session/root
}

type contextConnKey struct {
	session string
	root    string
}

func (s *server) close() {
	s.contextMu.Lock()
	conns := make([]*rpc, 0, len(s.contextConns))
	for key, conn := range s.contextConns {
		conns = append(conns, conn)
		delete(s.contextConns, key)
	}
	s.contextMu.Unlock()
	for _, conn := range conns {
		conn.close()
	}
	if s.conn != nil {
		s.conn.close()
	}
}

// ServerState is one server as the routes and Node see it.
type ServerState struct {
	Name                         string
	Initialized                  bool
	LastError                    *string
	SupportsResourceSubscription bool
	Tools                        []*jsonx.Object
	Resources                    []*jsonx.Object
	ResourceTemplates            []*jsonx.Object
}

// Snapshot is the published state.
type Snapshot struct {
	Seq     int64
	Servers []ServerState
}

func (m *Manager) configPath() string {
	if m.ConfigPath != "" {
		return m.ConfigPath
	}
	return ConfigPath()
}

// View is the last published state.
func (m *Manager) View() *Snapshot {
	if s := m.view.Load(); s != nil {
		return s
	}
	return &Snapshot{}
}

func (m *Manager) snapshot() *Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	s := &Snapshot{Seq: m.seq, Servers: make([]ServerState, 0, len(m.servers))}
	for _, sv := range m.servers {
		s.Servers = append(s.Servers, ServerState{
			Name: sv.name, Initialized: sv.initialized, LastError: sv.lastError,
			SupportsResourceSubscription: sv.supportsSub,
			Tools:                        append([]*jsonx.Object(nil), sv.tools...),
			Resources:                    append([]*jsonx.Object(nil), sv.resources...),
			ResourceTemplates:            append([]*jsonx.Object(nil), sv.templates...),
		})
	}
	return s
}

// JSON is the state as Node's bridge takes it.
func (s *Snapshot) JSON() *jsonx.Object {
	list := make([]any, 0, len(s.Servers))
	for _, sv := range s.Servers {
		o := jsonx.NewObject()
		o.Set("name", sv.Name)
		o.Set("initialized", sv.Initialized)
		if sv.LastError != nil {
			o.Set("lastError", *sv.LastError)
		}
		o.Set("supportsResourceSubscription", sv.SupportsResourceSubscription)
		o.Set("tools", objs(sv.Tools))
		o.Set("resources", objs(sv.Resources))
		o.Set("resourceTemplates", objs(sv.ResourceTemplates))
		list = append(list, o)
	}
	out := jsonx.NewObject()
	out.Set("seq", s.Seq)
	out.Set("servers", list)
	return out
}

func objs(l []*jsonx.Object) []any {
	out := make([]any, len(l))
	for i, o := range l {
		out[i] = o
	}
	return out
}

// Status is getStatus().
func (s *Snapshot) Status() []any {
	out := make([]any, 0, len(s.Servers))
	for _, sv := range s.Servers {
		o := jsonx.NewObject()
		o.Set("name", sv.Name)
		o.Set("initialized", sv.Initialized)
		o.Set("toolCount", len(sv.Tools))
		o.Set("resourceCount", len(sv.Resources))
		if sv.LastError != nil {
			o.Set("lastError", *sv.LastError)
		}
		out = append(out, o)
	}
	return out
}

// publish hands Node the current state, then makes it the Go view, so a
// route answer never runs ahead of what Node's tools see.
func (m *Manager) publish() {
	m.pubMu.Lock()
	defer m.pubMu.Unlock()
	s := m.snapshot()
	if m.Publish != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := m.Publish(ctx, s.JSON()); err != nil {
			log.Printf("[MCP] publish state to Node: %v", err)
		}
		cancel()
	}
	m.view.Store(s)
}

func (m *Manager) get(name string) *server {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.servers {
		if s.name == name {
			return s
		}
	}
	return nil
}

// set is servers.set(name, sv): an existing key keeps its position.
func (m *Manager) set(sv *server) {
	m.mu.Lock()
	for i, s := range m.servers {
		if s.name == sv.name {
			m.servers[i] = sv
			m.mu.Unlock()
			return
		}
	}
	m.servers = append(m.servers, sv)
	m.mu.Unlock()
}

func (m *Manager) remove(name string) *server {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range m.servers {
		if s.name == name {
			m.servers = append(m.servers[:i:i], m.servers[i+1:]...)
			return s
		}
	}
	return nil
}

// Initialize is initialize(): start every configured server once.
func (m *Manager) Initialize(ctx context.Context) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.initializeLocked()
}

func (m *Manager) initializeLocked() {
	if m.initialized {
		return
	}
	cfg, err := ReadConfig(m.configPath())
	if err != nil {
		cfg = jsonx.NewObject()
		cfg.Set("mcpServers", jsonx.NewObject())
	}
	servers := m.withPlugins(cfg)
	var wg sync.WaitGroup
	for _, name := range servers.Keys() {
		wg.Add(1)
		go func(name string, c any) {
			defer wg.Done()
			m.startServer(name, c)
		}(name, servers.Val(name))
	}
	wg.Wait()
	m.initialized = true
	m.publish()
}

// withPlugins is mcp.json's servers and, with Plugins set, the plugins'.
func (m *Manager) withPlugins(cfg *jsonx.Object) *jsonx.Object {
	servers, _ := jsonx.AsObject(cfg.Val("mcpServers"))
	if m.Plugins != nil {
		return m.Plugins(servers)
	}
	return servers
}

// Refresh is refresh(): stop everything, then initialize again. Calls that
// arrive while one is waiting to start share it.
func (m *Manager) Refresh(ctx context.Context) error {
	m.refMu.Lock()
	if c := m.pending; c != nil {
		m.refMu.Unlock()
		select {
		case <-c.done:
			return c.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c := &refreshCall{done: make(chan struct{})}
	m.pending = c
	m.refMu.Unlock()

	m.opMu.Lock()
	m.refMu.Lock()
	if m.pending == c {
		m.pending = nil
	}
	m.refMu.Unlock()
	m.stopAllLocked()
	m.initialized = false
	m.initializeLocked()
	m.opMu.Unlock()
	close(c.done)
	return nil
}

// Reconnect is reconnectServer(name).
func (m *Manager) Reconnect(ctx context.Context, name string) (bool, string) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	cfg, err := ReadConfig(m.configPath())
	if err != nil {
		cfg = jsonx.NewObject()
		cfg.Set("mcpServers", jsonx.NewObject())
	}
	servers := m.withPlugins(cfg)
	c, ok := servers.Get(name)
	if !ok || !jsonx.Truthy(c) {
		return false, `Server "` + name + `" not found in config`
	}
	m.stopServer(name)
	m.startServer(name, c)
	if sv := m.get(name); sv != nil && sv.initialized {
		return true, ""
	} else if sv != nil && sv.lastError != nil && *sv.lastError != "" {
		return false, *sv.lastError
	}
	return false, "Failed to connect"
}

// StopAll is stopAll().
func (m *Manager) StopAll() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.stopAllLocked()
}

func (m *Manager) stopAllLocked() {
	m.mu.Lock()
	names := make([]string, len(m.servers))
	for i, s := range m.servers {
		names[i] = s.name
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, n := range names {
		sv := m.remove(n)
		if sv != nil {
			wg.Add(1)
			go func(s *server) { defer wg.Done(); s.close() }(sv)
		}
	}
	m.publish()
	wg.Wait()
	m.initialized = false
}

func (m *Manager) stopServer(name string) {
	sv := m.remove(name)
	m.publish()
	if sv != nil {
		sv.close()
	}
}

// race runs fn, failing with msg after d (the call goes on unobserved, as
// Promise.race leaves it).
func race[T any](d time.Duration, msg string, fn func() (T, error)) (T, error) {
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := fn()
		ch <- res{v, err}
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		var zero T
		return zero, errors.New(msg)
	}
}

// stderrRing is the per-server stderr buffer (last 10 trimmed chunks).
type stderrRing struct {
	mu    sync.Mutex
	lines []string
	off   bool
}

func (s *stderrRing) push(chunk string) {
	log.Printf("[MCP:stderr] %s", strings.TrimSpace(chunk))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return
	}
	s.lines = append(s.lines, jsonx.TrimJS(chunk))
	if len(s.lines) > 10 {
		s.lines = s.lines[1:]
	}
}

// drop is stderrBuffers.delete(name).
func (s *stderrRing) drop() {
	s.mu.Lock()
	s.off, s.lines = true, nil
	s.mu.Unlock()
}

// format is formatErrorMessage(error, name).
func (s *stderrRing) format(err error) string {
	msg := err.Error()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lines) > 0 {
		msg = strings.Join(s.lines, "\n") + "\n\n" + msg
	}
	return msg
}

// startServer is startServer(name, config).
func (m *Manager) startServer(name string, c any) {
	cfg, ok := jsonx.AsObject(c)
	if !ok {
		return // 'url' in config throws outside the try: nothing is listed
	}
	stdio := cfg.Has("command")
	remoteCfg := cfg.Has("url")
	if !stdio && !remoteCfg {
		log.Printf("[MCP:%s] Unknown config type", name)
		return
	}
	ring := &stderrRing{}
	if !stdio {
		ring.drop() // only stdio servers have a buffer
	}
	fail := func(err error) {
		msg := ring.format(err)
		log.Printf("[MCP:%s] Failed to start server: %s", name, msg)
		if sv := m.get(name); sv != nil {
			m.mu.Lock()
			sv.lastError = &msg
			m.mu.Unlock()
		} else {
			m.set(&server{name: name, lastError: &msg, subscribed: map[string]bool{}})
		}
		ring.drop()
		m.publish()
	}

	connectSecs, configured := startupTimeoutSec(cfg)
	if !configured {
		connectSecs = remoteConnectTimeoutSec
		if stdio {
			connectSecs = stdioConnectTimeoutSec
		}
	}
	listTimeout := listSecs(cfg)

	var conn *rpc
	var caps *jsonx.Object
	var err error
	if stdio {
		conn, caps, err = m.connectStdio(cfg, ring, connectSecs)
	} else {
		conn, caps, err = m.connectRemote(name, cfg, connectSecs)
	}
	if err != nil {
		fail(err)
		return
	}
	sv := &server{
		name: name, conn: conn, config: cfg, stdio: stdio, connectSecs: connectSecs,
		listSecs: listTimeout, subscribed: map[string]bool{}, withOutput: map[string]bool{},
		contextConns: map[contextConnKey]*rpc{},
	}
	m.set(sv)
	m.publish()

	res, err := listAll(conn, "tools/list", "tools", "listTools", listTimeout)
	var tools []*jsonx.Object
	if err == nil {
		tools, sv.withOutput, err = parseTools(res)
	}
	if err != nil {
		fail(err)
		return
	}
	m.mu.Lock()
	sv.tools = tools
	m.mu.Unlock()

	if rc, ok := caps.Get("resources"); ok && jsonx.Truthy(rc) {
		sub := false
		if ro, ok := jsonx.AsObject(rc); ok {
			sub = ro.Val("subscribe") == true
		}
		m.mu.Lock()
		sv.supportsSub = sub
		m.mu.Unlock()
		if res, err := listAll(conn, "resources/list", "resources", "listResources", listTimeout); err == nil {
			if list, err := parseResources(res); err == nil {
				m.mu.Lock()
				sv.resources = list
				m.mu.Unlock()
			} else {
				log.Printf("[MCP:%s] Failed to list resources: %v", name, err)
			}
		} else {
			log.Printf("[MCP:%s] Failed to list resources: %v", name, err)
		}
		if res, err := listAll(conn, "resources/templates/list", "resourceTemplates", "listResourceTemplates", listTimeout); err == nil {
			if list, err := parseTemplates(res); err == nil {
				m.mu.Lock()
				sv.templates = list
				m.mu.Unlock()
			} else {
				log.Printf("[MCP:%s] Failed to list resource templates: %v", name, err)
			}
		} else {
			log.Printf("[MCP:%s] Failed to list resource templates: %v", name, err)
		}
		conn.setNotificationHandler(func(method string, params *jsonx.Object) {
			m.onNotification(name, method, params)
		})
	}
	m.mu.Lock()
	sv.initialized = true
	sv.lastError = nil
	m.mu.Unlock()
	ring.drop()
	m.publish()
	log.Printf("[MCP:%s] Server initialized with %d tools, %d resources", name, len(sv.tools), len(sv.resources))
}

func parseTools(res any) ([]*jsonx.Object, map[string]bool, error) {
	list, err := listOf(res, "tools", true)
	if err != nil {
		return nil, nil, err
	}
	out := make([]*jsonx.Object, 0, len(list))
	withOutput := map[string]bool{}
	for _, e := range list {
		t, hasOut, err := toolEntry(e)
		if err != nil {
			return nil, nil, err
		}
		if hasOut {
			withOutput[t.Val("name").(string)] = true
		}
		out = append(out, t)
	}
	return out, withOutput, nil
}

func parseResources(res any) ([]*jsonx.Object, error) {
	list, err := listOf(res, "resources", true)
	if err != nil {
		return nil, err
	}
	out := make([]*jsonx.Object, 0, len(list))
	for _, e := range list {
		r, err := resourceEntry(e)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func parseTemplates(res any) ([]*jsonx.Object, error) {
	list, err := listOf(res, "resourceTemplates", true)
	if err != nil {
		return nil, err
	}
	out := make([]*jsonx.Object, 0, len(list))
	for _, e := range list {
		r, err := templateEntry(e)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// connectStdio is createStdioTransport + client.connect with the 60s cap.
func (m *Manager) connectStdio(cfg *jsonx.Object, ring *stderrRing, secs float64) (*rpc, *jsonx.Object, error) {
	return m.connectStdioAt(cfg, ring, secs, "", "")
}

// connectStdioAt starts a stdio child with a fixed cwd and roots binding. The
// binding is chosen before start and never mutated while the process lives.
func (m *Manager) connectStdioAt(cfg *jsonx.Object, ring *stderrRing, secs float64, cwdOverride, rootURI string) (*rpc, *jsonx.Object, error) {
	command, isStr := cfg.Val("command").(string)
	if !isStr {
		return nil, nil, fmt.Errorf(`The "file" argument must be of type string. Received %s`, receivedJS(cfg.Val("command")))
	}
	if command == "" {
		return nil, nil, errors.New("The argument 'file' cannot be empty. Received ''")
	}
	var args []string
	if a, ok := cfg.Val("args").([]any); ok {
		for _, e := range a {
			args = append(args, jsonx.ToString(e))
		}
	}
	env, _ := jsonx.AsObject(cfg.Val("env"))
	proxy := ""
	if m.ProxyEnv != nil {
		proxy = m.ProxyEnv()
	}
	noProxy := ""
	if m.NoProxyEnv != nil {
		noProxy = m.NoProxyEnv()
	}
	conn := newRPC()
	conn.setRoots(rootURI)
	cwd, _ := cfg.Val("cwd").(string)
	if cwdOverride != "" {
		cwd = cwdOverride
	}
	t := &stdioTransport{command: command, args: args, env: stdioEnv(env, proxy, noProxy), cwd: cwd, h: conn.handlers(), onStderr: ring.push}
	conn.t = t
	caps, err := m.connect(conn, secs)
	if err != nil {
		return nil, nil, err
	}
	return conn, caps, nil
}

// receivedJS is Node's ERR_INVALID_ARG_TYPE "Received …" tail.
func receivedJS(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "type boolean (" + jsonx.ToString(x) + ")"
	case float64:
		return "type number (" + jsonx.ToString(x) + ")"
	case []any:
		return "an instance of Array"
	default:
		return "an instance of Object"
	}
}

// connect starts the transport and runs the handshake, capped at secs.
func (m *Manager) connect(conn *rpc, secs float64) (*jsonx.Object, error) {
	d := secsDuration(secs)
	caps, err := race(d, "Connection timeout after "+jsonx.FormatNumber(secs)+"s", func() (*jsonx.Object, error) {
		ctx, cancel := context.WithTimeout(context.Background(), d+time.Second)
		defer cancel()
		if err := conn.t.start(ctx); err != nil {
			conn.close()
			return nil, err
		}
		caps, err := conn.initialize(ctx, d+time.Second)
		if err != nil {
			conn.close()
			return nil, err
		}
		return caps, nil
	})
	if err != nil {
		go conn.close()
		return nil, err
	}
	return caps, nil
}

// connectRemote is connectRemoteServer: Streamable HTTP first, then SSE
// (or SSE only when the config says so).
func (m *Manager) connectRemote(name string, cfg *jsonx.Object, secs float64) (*rpc, *jsonx.Object, error) {
	raw := jsonx.ToString(cfg.Val("url"))
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || (u.Host == "" && (u.Scheme == "http" || u.Scheme == "https")) {
		return nil, nil, errors.New("Invalid URL")
	}
	if m.OAuth != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		m.OAuth.Prepare(ctx, name, raw)
		cancel()
	}
	headers, _ := jsonx.AsObject(cfg.Val("headers"))
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	if m.Poppy != nil {
		domain := ""
		switch p := cfg.Val("poppy").(type) {
		case string:
			domain = strings.TrimSpace(p)
		case bool:
			if !p {
				domain = "off"
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		client = m.Poppy.MCPClient(ctx, name, u.String(), domain, client)
		cancel()
	}
	base := remote{name: name, url: u.String(), headers: headers, oauth: m.OAuth, client: client}
	if !jsonx.Truthy(cfg.Val("transport")) || cfg.Val("transport") != "sse" {
		conn := newRPC()
		r := base
		r.h = conn.handlers()
		conn.t = newStreamable(r)
		caps, serr := m.connect(conn, secs)
		if serr == nil {
			return conn, caps, nil
		}
		log.Printf("[MCP:%s] Streamable HTTP failed: %v; falling back to SSE", name, serr)
		conn2 := newRPC()
		r2 := base
		r2.h = conn2.handlers()
		conn2.t = newSSE(r2)
		caps, eerr := m.connect(conn2, secs)
		if eerr == nil {
			return conn2, caps, nil
		}
		return nil, nil, fmt.Errorf("Streamable HTTP error: %s; SSE error: %s", serr.Error(), eerr.Error())
	}
	conn := newRPC()
	r := base
	r.h = conn.handlers()
	conn.t = newSSE(r)
	caps, err := m.connect(conn, secs)
	if err != nil {
		return nil, nil, err
	}
	return conn, caps, nil
}

// onNotification runs the resource notification handlers.
func (m *Manager) onNotification(name, method string, params *jsonx.Object) {
	switch method {
	case "notifications/resources/list_changed":
		m.refreshResources(name)
		d := jsonx.NewObject()
		d.Set("serverName", name)
		m.emit("resources_changed", d)
	case "notifications/resources/updated":
		if params == nil {
			return
		}
		uri, ok := params.Val("uri").(string)
		if !ok {
			return
		}
		d := jsonx.NewObject()
		d.Set("serverName", name)
		d.Set("uri", uri)
		m.emit("resource_updated", d)
	}
}

func (m *Manager) emit(typ string, d *jsonx.Object) {
	if m.Emit == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Emit(ctx, typ, d); err != nil {
		log.Printf("[MCP] emit %s to Node: %v", typ, err)
	}
}

// refreshResources is refreshServerResources(name).
func (m *Manager) refreshResources(name string) {
	sv := m.get(name)
	if sv == nil || !sv.initialized || sv.conn == nil {
		return
	}
	res, err := listAll(sv.conn, "resources/list", "resources", "listResources", sv.listSecs)
	if err == nil {
		var list []*jsonx.Object
		if list, err = parseResources(res); err == nil {
			m.mu.Lock()
			sv.resources = list
			m.mu.Unlock()
			m.publish()
			return
		}
	}
	log.Printf("[MCP:%s] Failed to refresh resources: %v", name, err)
}

func (m *Manager) ready(name string) (*server, error) {
	sv := m.get(name)
	if sv == nil || !sv.initialized || sv.conn == nil {
		return nil, errors.New("MCP server not available: " + name)
	}
	return sv, nil
}

// localWorkspaceRoot accepts only a verified local directory. Remote paths,
// relative paths and missing paths deliberately fall back to the configured
// stdio cwd without sending an unverified root to the child.
func localWorkspaceRoot(ctx context.Context) (root, rootURI string, ok bool) {
	w := workspaceOf(ctx)
	if w.HostID != "" || w.Path == "" || !filepath.IsAbs(w.Path) {
		return "", "", false
	}
	root, err := filepath.Abs(w.Path)
	if err != nil {
		return "", "", false
	}
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return "", "", false
	}
	rootURI = (&url.URL{Scheme: "file", Path: filepath.ToSlash(root)}).String()
	return root, rootURI, true
}

// connectionForCall returns the shared connection for calls without a usable
// local workspace, or a long-lived connection isolated by session and root.
// Roots are a connection-level MCP capability; sharing a connection between
// roots would let a concurrent server roots/list request observe the wrong
// workspace.
func (m *Manager) connectionForCall(ctx context.Context, sv *server) (*rpc, error) {
	if !sv.stdio {
		return sv.conn, nil
	}
	root, rootURI, ok := localWorkspaceRoot(ctx)
	if !ok {
		return sv.conn, nil
	}
	workspace := workspaceOf(ctx)
	key := contextConnKey{session: workspace.SessionID, root: root}
	sv.contextMu.Lock()
	if conn := sv.contextConns[key]; conn != nil {
		sv.contextMu.Unlock()
		return conn, nil
	}
	sv.contextMu.Unlock()

	ring := &stderrRing{}
	conn, _, err := m.connectStdioAt(sv.config, ring, sv.connectSecs, root, rootURI)
	if err != nil {
		return nil, errors.New(ring.format(err))
	}

	// A session can move between workspaces, but it must not retain every old
	// process it has visited. Drop the prior root after the replacement is ready.
	var stale []*rpc
	sv.contextMu.Lock()
	if existing := sv.contextConns[key]; existing != nil {
		sv.contextMu.Unlock()
		conn.close()
		return existing, nil
	}
	for oldKey, oldConn := range sv.contextConns {
		if oldKey.session == key.session && oldKey.root != key.root {
			stale = append(stale, oldConn)
			delete(sv.contextConns, oldKey)
		}
	}
	sv.contextConns[key] = conn
	sv.contextMu.Unlock()
	for _, oldConn := range stale {
		oldConn.close()
	}
	return conn, nil
}

// CallTool is callTool(server, tool, args) with args already normalized
// (Node does that against the tool's inputSchema before calling).
func (m *Manager) CallTool(ctx context.Context, serverName, toolName string, args any, hasArgs bool) (any, error) {
	sv, err := m.ready(serverName)
	if err != nil {
		return nil, err
	}
	conn, err := m.connectionForCall(ctx, sv)
	if err != nil {
		return nil, err
	}
	p := jsonx.NewObject()
	p.Set("name", toolName)
	if hasArgs {
		p.Set("arguments", args)
	}
	res, err := conn.request(ctx, "tools/call", p, toolCallTimeout)
	if err != nil {
		return nil, err
	}
	out, err := callToolResult(res)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	needs := sv.withOutput[toolName]
	m.mu.Unlock()
	if needs && !out.Has("structuredContent") && !jsonx.Truthy(out.Val("isError")) {
		return nil, &McpError{Code: -32600, Message: "Tool " + toolName + " has an output schema but did not return structured content"}
	}
	return out, nil
}

// ReadResource is readResource(server, uri).
func (m *Manager) ReadResource(ctx context.Context, serverName, uri string) (*jsonx.Object, error) {
	sv, err := m.ready(serverName)
	if err != nil {
		return nil, err
	}
	conn, err := m.connectionForCall(ctx, sv)
	if err != nil {
		return nil, err
	}
	p := jsonx.NewObject()
	p.Set("uri", uri)
	res, err := conn.request(ctx, "resources/read", p, 0)
	if err != nil {
		return nil, err
	}
	list, err := listOf(res, "contents", true)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("Resource not found: " + uri)
	}
	c, ok := jsonx.AsObject(list[0])
	if !ok {
		return nil, errInvalidResult
	}
	out := jsonx.NewObject()
	out.Set("uri", c.Val("uri"))
	if mt, ok := c.Get("mimeType"); ok && mt != nil {
		out.Set("mimeType", mt)
	}
	if t, ok := c.Val("text").(string); ok {
		out.Set("text", t)
		return out, nil
	}
	if b, ok := c.Val("blob").(string); ok {
		out.Set("blob", b)
		return out, nil
	}
	return nil, errors.New("Unknown resource content type for: " + uri)
}

// Subscribe is subscribeResource(server, uri).
func (m *Manager) Subscribe(ctx context.Context, serverName, uri string) error {
	sv, err := m.ready(serverName)
	if err != nil {
		return err
	}
	if !sv.supportsSub {
		return fmt.Errorf("Server %s does not support resource subscriptions", serverName)
	}
	p := jsonx.NewObject()
	p.Set("uri", uri)
	if _, err := sv.conn.request(ctx, "resources/subscribe", p, 0); err != nil {
		return err
	}
	m.mu.Lock()
	sv.subscribed[uri] = true
	m.mu.Unlock()
	return nil
}

// Unsubscribe is unsubscribeResource(server, uri): never fails.
func (m *Manager) Unsubscribe(ctx context.Context, serverName, uri string) {
	sv := m.get(serverName)
	if sv == nil || !sv.initialized || sv.conn == nil {
		return
	}
	m.mu.Lock()
	was := sv.subscribed[uri]
	m.mu.Unlock()
	if sv.supportsSub && was {
		p := jsonx.NewObject()
		p.Set("uri", uri)
		if _, err := sv.conn.request(ctx, "resources/unsubscribe", p, 0); err != nil {
			log.Printf("[MCP:%s] Failed to unsubscribe from resource: %v", serverName, err)
		}
	}
	m.mu.Lock()
	delete(sv.subscribed, uri)
	m.mu.Unlock()
}
