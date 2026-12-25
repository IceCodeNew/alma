package herdr

// The computers a computer's Herdr Core reaches over ssh, as its Alma lists,
// adds, renames and forgets them (/api/herdr/machines). Their workspaces and
// agents come in that computer's own snapshot (Workspace.Machine).

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// SSHMachine is one of them.
type SSHMachine struct {
	Name, Target, Host, State, Version string
}

// Connected reports whether Herdr Core has it on the line.
func (m SSHMachine) Connected() bool { return m.State == "connected" }

// MachineError is why a computer wasn't added, renamed or forgotten.
type MachineError struct {
	// Code: unreachable, hc_missing, incompatible, already_added, name_taken,
	// install_failed, bad_name, invalid_params, herdr_unavailable; "" when the
	// computer asked is older than all this.
	Code, Message, Hint string
}

func (e *MachineError) Error() string { return e.Message }

const (
	machineAddTimeout     = 100 * time.Second
	machineInstallTimeout = 11 * time.Minute
)

func machineErrorOf(r Response) *MachineError {
	o := jobj(jobj(r.JSON)["error"])
	return &MachineError{Code: jstr(o, "code"), Message: jstr(o, "message"), Hint: jstr(o, "hint")}
}

func sshMachineOf(v any) (SSHMachine, bool) {
	o := jobj(v)
	m := SSHMachine{Name: jstr(o, "name"), Target: jstr(o, "target"), Host: jstr(o, "host"), State: jstr(o, "state"), Version: jstr(o, "version")}
	return m, m.Name != ""
}

// Machines lists the computer's ssh computers; none on an older Alma.
func (s *Store) Machines(ctx context.Context) ([]SSHMachine, error) {
	r, err := s.Backend.Get(ctx, "/api/herdr/machines")
	if err != nil {
		return nil, err
	}
	l, _ := jobj(r.JSON)["machines"].([]any)
	var out []SSHMachine
	for _, v := range l {
		if m, ok := sshMachineOf(v); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *Store) machinePost(ctx context.Context, path string, body map[string]any, timeout time.Duration) (Response, error) {
	b := *s.Backend
	b.HTTP = &http.Client{Timeout: timeout}
	if s.Backend.HTTP != nil {
		b.HTTP.Transport = s.Backend.HTTP.Transport
	}
	r, err := b.Post(ctx, path, body)
	if err != nil {
		return r, err
	}
	if !r.OK || jobj(r.JSON) == nil { // an older Alma answers with its web app
		return r, machineErrorOf(r)
	}
	return r, nil
}

// AddMachine adds the computer ssh reaches as target, under name ("" is
// Herdr Core's pick); install copies Herdr Core there first.
func (s *Store) AddMachine(ctx context.Context, target, name string, install bool) (SSHMachine, error) {
	body, timeout := map[string]any{"target": target}, machineAddTimeout
	if name != "" {
		body["name"] = name
	}
	if install {
		body["install"], timeout = true, machineInstallTimeout
	}
	r, err := s.machinePost(ctx, "/api/herdr/machines", body, timeout)
	if err != nil {
		return SSHMachine{}, err
	}
	m, _ := sshMachineOf(jobj(r.JSON)["machine"])
	return m, nil
}

// RenameMachine names one of them anew.
func (s *Store) RenameMachine(ctx context.Context, name, to string) error {
	_, err := s.machinePost(ctx, "/api/herdr/machines/rename", map[string]any{"name": name, "to": to}, time.Minute)
	return err
}

// RemoveMachine forgets one; what runs there goes on.
func (s *Store) RemoveMachine(ctx context.Context, name string) error {
	_, err := s.machinePost(ctx, "/api/herdr/machines/remove", map[string]any{"name": name}, time.Minute)
	return err
}

// MachineAgents are the agents installed on one of them, empty when none is;
// nil when it can't say.
func (s *Store) MachineAgents(ctx context.Context, name string) []AgentKind {
	r, err := s.Backend.Get(ctx, "/api/herdr/agents?machine="+url.QueryEscape(name))
	if err != nil || !r.OK || jstr(jobj(r.JSON), "machine") != name { // an older Alma answers for itself
		return nil
	}
	l, ok := jobj(r.JSON)["installed"].([]any)
	if !ok {
		return nil
	}
	kinds := []AgentKind{}
	for _, v := range l {
		if k, ok := v.(string); ok && k != "" {
			kinds = append(kinds, AgentKind(k))
		}
	}
	return kinds
}

// SSHConfigHosts are the names in the computer's ~/.ssh/config.
func (s *Store) SSHConfigHosts(ctx context.Context) []string {
	r, err := s.Backend.Get(ctx, "/api/remote-hosts/ssh-config")
	if err != nil || !r.OK {
		return nil
	}
	l, _ := r.JSON.([]any)
	var out []string
	for _, v := range l {
		if name := jstr(jobj(v), "alias"); name != "" {
			out = append(out, name)
		}
	}
	return out
}
