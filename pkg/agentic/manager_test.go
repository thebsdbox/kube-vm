package agentic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/pkg/agentic/egress"
)

const testToken = "ghp_testtoken0123456789"

type fakeGuest struct {
	mu       sync.Mutex
	commands []string
	stdin    map[string]string
	prompts  []string
	running  chan struct{}
	// installFail, when set, is the error the helper reports for install.
	installFail string
	// models is the helper's models output; staleHelper makes the next
	// models call fail like a helper that predates the command.
	models      string
	staleHelper bool
}

func (g *fakeGuest) Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	g.mu.Lock()
	g.commands = append(g.commands, cmd)
	if g.stdin == nil {
		g.stdin = map[string]string{}
	}
	if strings.Contains(cmd, "'inject-stdin'") {
		g.stdin[cmd[strings.LastIndex(cmd, " ")+1:]] = string(in)
	}
	g.mu.Unlock()
	switch {
	case strings.Contains(cmd, "'setup'"):
		io.WriteString(out, "uid=1000 gid=1001 home=/home/ubuntu\n")
	case strings.Contains(cmd, "'install'"):
		g.mu.Lock()
		fail := g.installFail
		g.mu.Unlock()
		if fail != "" {
			io.WriteString(out, "==> installing @github/copilot\nkube-vm-agent: "+fail+"\n")
			return 1, nil
		}
		io.WriteString(out, "git installed 2.43.0\ncopilot installed 1.0.0\n")
	case strings.Contains(cmd, "'models'"):
		g.mu.Lock()
		stale, models := g.staleHelper, g.models
		g.staleHelper = false
		g.mu.Unlock()
		if stale {
			io.WriteString(out, "kube-vm-agent: usage: kube-vm-agent check|install|run\n")
			return 1, nil
		}
		io.WriteString(out, models)
	case strings.Contains(cmd, "'run'"):
		g.mu.Lock()
		g.prompts = append(g.prompts, string(in))
		g.mu.Unlock()
		if strings.Contains(string(in), "wait") {
			io.WriteString(out, "working\n")
			close(g.running)
			<-ctx.Done()
			return -1, ctx.Err()
		}
		// Agents may echo keys; the stored transcript must not.
		fmt.Fprintf(out, "using %s\ndone\n", testToken)
	}
	return 0, nil
}

func (g *fakeGuest) Shell(context.Context, int, int) (io.ReadWriteCloser, error) {
	return nil, errors.New("not supported")
}
func (g *fakeGuest) HostKey() string { return "SHA256:fakehostkey" }
func (g *fakeGuest) Close() error    { return nil }

// fakeEgress records the policies the manager sets on the VM's filter.
type fakeEgress struct {
	mu       sync.Mutex
	policy   egress.Policy
	policies []egress.Policy
}

func (f *fakeEgress) Policy() egress.Policy {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.policy
}

func (f *fakeEgress) SetPolicy(p egress.Policy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.policy = p
	f.policies = append(f.policies, p)
	return nil
}

func (f *fakeEgress) Decisions() []egress.Decision { return nil }
func (f *fakeEgress) Stats() egress.Stats          { return egress.Stats{} }
func (f *fakeEgress) Active() bool                 { return true }

type injected struct {
	path         string
	data         string
	mode         uint32
	owner, group uint32
}

type harness struct {
	m         *Manager
	dir       string
	guest     *fakeGuest
	mu        sync.Mutex
	payload   map[string]any
	injected  []injected
	injectErr error
	started   map[string]bool
	egress    EgressController
	stopped   []string
	deleted   []string
	// stopGate, when set, blocks Shutdown until it is closed.
	stopGate chan struct{}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{dir: t.TempDir(), guest: &fakeGuest{running: make(chan struct{})}, started: map[string]bool{}}
	started := h.started
	m, err := NewManager(Options{
		Dir: h.dir,
		Backend: Backend{
			Start: func(uid string, payload map[string]any) (string, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				started[uid], h.payload = true, payload
				return uid, nil
			},
			Examine: func(uid string) (control.VMDetails, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				if !started[uid] {
					return control.VMDetails{}, errors.New("unknown uid")
				}
				return control.VMDetails{NATGuestIP: "10.0.2.15", SSHPrivateKey: "PRIVATE KEY"}, nil
			},
			Shutdown: func(uid string) error {
				h.mu.Lock()
				gate := h.stopGate
				h.stopped = append(h.stopped, uid)
				h.mu.Unlock()
				if gate != nil {
					<-gate
				}
				return nil
			},
			Delete: func(uid string) error {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.deleted = append(h.deleted, uid)
				delete(started, uid)
				return nil
			},
			ProtectMemory: func(string) error { return nil },
			VSockSocket:   func(uid string) string { return "/run/kube-vm/" + uid + ".vsock" },
			Egress: func(string) EgressController {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.egress
			},
		},
		Dial: func(ctx context.Context, address, user string, key []byte, pinned string) (Guest, error) {
			if address != "10.0.2.15:22" || user != "ubuntu" || string(key) != "PRIVATE KEY" {
				return nil, fmt.Errorf("unexpected dial %s %s", address, user)
			}
			return h.guest, nil
		},
		Inject: func(ctx context.Context, backend, path string, data []byte, mode, owner, group uint32) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.injectErr != nil {
				return h.injectErr
			}
			h.injected = append(h.injected, injected{path, string(data), mode, owner, group})
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	h.m = m
	if _, err := m.PutSecret("test", "copilot", "COPILOT_GITHUB_TOKEN", "", []byte(testToken)); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) create(t *testing.T, transport string) Session {
	t.Helper()
	return h.createWith(t, CreateRequest{
		Name: "demo", Agents: []string{"copilot"}, SecretTransport: transport,
		Secrets: []SecretBinding{{Name: "copilot"}},
		Payload: map[string]any{"base_disk": "ubuntu-agentic", "mem": 4096, "snapshot": ""},
	})
}

// createWith creates a session and waits for provisioning to finish.
func (h *harness) createWith(t *testing.T, req CreateRequest) Session {
	t.Helper()
	s, err := h.m.Create("web:test", req)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := h.m.Session(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != StateProvisioning {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("provisioning did not finish")
	return Session{}
}

func (h *harness) auditTypes(session string) []string {
	var out []string
	for _, e := range h.m.Audit(session, 0) {
		out = append(out, e.Type)
	}
	return out
}

func waitPrompt(t *testing.T, m *Manager, session, id string) (string, Interaction) {
	t.Helper()
	var out strings.Builder
	var offset int64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		chunk, err := m.Stream(session, id, offset)
		if err != nil {
			t.Fatal(err)
		}
		out.WriteString(chunk.Data)
		offset = chunk.Offset
		if chunk.Done {
			return out.String(), chunk.Interaction
		}
	}
	t.Fatal("prompt did not finish")
	return "", Interaction{}
}

func TestManagerInjectsOverVSockAndRedactsPrompts(t *testing.T) {
	h := newHarness(t)
	s := h.create(t, "")
	if s.State != StateReady || s.InjectedVia != TransportVSock || !s.ProtectMemory {
		t.Fatalf("session = %s via %q protect=%v: %s", s.State, s.InjectedVia, s.ProtectMemory, s.Error)
	}
	if h.payload["vsock"] != defaultVSock || h.payload["nat"] != true || h.payload["egress"] == nil {
		t.Fatalf("start payload = %v", h.payload)
	}
	if _, ok := h.payload["snapshot"]; ok {
		t.Fatalf("empty snapshot was forwarded to VM start: %v", h.payload)
	}
	if access, _ := h.payload["ssh_access"].(map[string]any); access["user"] != "ubuntu" {
		t.Fatalf("ssh_access = %v", h.payload["ssh_access"])
	}

	if len(h.injected) != 2 {
		t.Fatalf("injected = %+v", h.injected)
	}
	for _, f := range h.injected {
		if !strings.HasPrefix(f.path, "/etc/kube-vm-agent/secrets.") || f.mode != 0o400 || f.owner != 1000 || f.group != 1001 {
			t.Fatalf("injected file = %+v", f)
		}
		if !strings.Contains(f.data, testToken) {
			t.Fatalf("%s does not carry the key", f.path)
		}
	}
	for _, cmd := range h.guest.commands {
		if strings.Contains(cmd, "inject-stdin") || strings.Contains(cmd, testToken) {
			t.Fatalf("key sent over SSH: %s", cmd)
		}
	}

	it, err := h.m.Prompt("cli:tester", PromptRequest{Session: s.ID, Agent: "copilot", Prompt: "review with " + testToken})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(it.Prompt, testToken) {
		t.Fatal("stored prompt is not redacted")
	}
	out, final := waitPrompt(t, h.m, s.ID, it.ID)
	if final.State != PromptSucceeded || final.ExitCode == nil || *final.ExitCode != 0 {
		t.Fatalf("interaction = %+v", final)
	}
	if out != "using [REDACTED:copilot]\ndone\n" {
		t.Fatalf("output = %q", out)
	}
	if got := h.guest.prompts; len(got) != 1 || got[0] != "review with "+testToken {
		t.Fatalf("guest prompts = %q", got)
	}

	types := strings.Join(h.auditTypes(s.ID), ",")
	for _, want := range []string{"session.created", "ssh.hostkey_pinned", "secrets.injected", "session.ready", "prompt.submitted", "prompt.finished"} {
		if !strings.Contains(types, want) {
			t.Fatalf("audit %s missing %s", types, want)
		}
	}
	if r := h.m.VerifyAudit(); !r.Valid {
		t.Fatalf("audit verify = %+v", r)
	}
	// Nothing persisted outside the encrypted vault may contain the key.
	filepath.WalkDir(h.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == vaultFile {
			return err
		}
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), testToken) {
			t.Errorf("%s contains the key", path)
		}
		return nil
	})
}

func TestManagerInstallsGitForRepositoryClones(t *testing.T) {
	h := newHarness(t)
	policy, err := egress.NormalizePolicy(egress.Policy{Mode: egress.ModeAllowlist, Domains: []string{"github.com"}})
	if err != nil {
		t.Fatal(err)
	}
	filter := &fakeEgress{policy: policy}
	h.mu.Lock()
	h.egress = filter
	h.mu.Unlock()

	plain := h.create(t, "")
	s := h.createWith(t, CreateRequest{
		Name: "repo", Agents: []string{"copilot"}, Egress: policy,
		Secrets: []SecretBinding{{Name: "copilot"}}, Repository: "https://github.com/org/project.git",
		Payload: map[string]any{"base_disk": "ubuntu-agentic"},
	})
	if plain.State != StateReady || s.State != StateReady {
		t.Fatalf("sessions = %s (%s), %s (%s)", plain.State, plain.Error, s.State, s.Error)
	}
	var installs, clones []string
	for _, cmd := range h.guest.commands {
		if strings.Contains(cmd, "'install'") {
			installs = append(installs, cmd)
		}
		if strings.Contains(cmd, "'clone'") {
			clones = append(clones, cmd)
		}
	}
	// Only the session with a repository requires git.
	if len(installs) != 2 || strings.Contains(installs[0], "--require-git") ||
		!strings.HasSuffix(installs[1], "'install' 'ubuntu' 'missing' '--require-git' 'copilot'") {
		t.Fatalf("install commands = %q", installs)
	}
	if len(clones) != 1 || !strings.HasSuffix(clones[0], "'clone' 'https://github.com/org/project.git' 'project'") {
		t.Fatalf("clone commands = %q", clones)
	}
	for _, p := range s.Phases {
		if p.Name == "install" && !strings.Contains(p.Detail, "git installed 2.43.0") {
			t.Fatalf("install phase = %+v", p)
		}
	}

	// Both installs widen the allowlist with the package mirrors git is
	// installed from, then restore it.
	filter.mu.Lock()
	defer filter.mu.Unlock()
	if len(filter.policies) != 4 {
		t.Fatalf("policies = %+v", filter.policies)
	}
	widened := strings.Join(filter.policies[2].Domains, ",")
	for _, d := range []string{"archive.ubuntu.com", "deb.debian.org", "dl-cdn.alpinelinux.org", "nodejs.org", "registry.npmjs.org"} {
		if !strings.Contains(widened, d) {
			t.Fatalf("install allowlist %s lacks %s", widened, d)
		}
	}
	if got := strings.Join(filter.policy.Domains, ","); got != "github.com" {
		t.Fatalf("restored allowlist = %s", got)
	}
}

func TestManagerConfiguresGitCredentials(t *testing.T) {
	h := newHarness(t)
	for _, repo := range []string{"", "https://github.com/org/project.git", "https://GitLab.example.com:8443/org/tool"} {
		name := "git" + strconv.Itoa(len(repo))
		s := h.createWith(t, CreateRequest{
			Name: name, Agents: []string{"copilot"}, Secrets: []SecretBinding{{Name: "copilot"}},
			Repository: repo, Payload: map[string]any{"base_disk": "ubuntu-agentic"},
		})
		if s.State != StateReady {
			t.Fatalf("%s: state = %s (%s)", name, s.State, s.Error)
		}
	}
	var setups []string
	setupAt, cloneAt := -1, -1
	h.guest.mu.Lock()
	for i, cmd := range h.guest.commands {
		if strings.Contains(cmd, "'clone' 'https://github.com/org/project.git'") {
			cloneAt = i
		}
		if !strings.Contains(cmd, "'git-setup'") {
			continue
		}
		if len(setups) == 1 {
			setupAt = i
		}
		setups = append(setups, cmd)
	}
	h.guest.mu.Unlock()
	// git is configured as the SSH user (no sudo) before the clone.
	want := []string{helperPath + " 'git-setup'", helperPath + " 'git-setup'", helperPath + " 'git-setup' 'gitlab.example.com:8443'"}
	if !slices.Equal(setups, want) {
		t.Fatalf("git-setup commands = %q, want %q", setups, want)
	}
	if setupAt < 0 || cloneAt < setupAt {
		t.Fatalf("git-setup at %d, clone at %d", setupAt, cloneAt)
	}
}

func TestManagerRejectsSnapshotRestore(t *testing.T) {
	h := newHarness(t)
	_, err := h.m.Create("web:test", CreateRequest{
		Name: "demo", Agents: []string{"copilot"},
		Payload: map[string]any{"base_disk": "ubuntu-agentic", "snapshot": "/tmp/checkpoint.snap"},
	})
	if err == nil || !strings.Contains(err.Error(), "agent sessions cannot restore snapshots") {
		t.Fatalf("Create error = %v", err)
	}
}

func TestManagerRejectsStaticGuestNetwork(t *testing.T) {
	h := newHarness(t)
	_, err := h.m.Create("web:test", CreateRequest{
		Name: "demo", Agents: []string{"copilot"},
		Payload: map[string]any{"base_disk": "ubuntu-agentic", "guest_config": map[string]any{
			"network": map[string]any{"interfaces": []any{map[string]any{"name": "eth0", "mode": "static", "addresses": []any{"10.0.2.15/24"}}}},
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "agent VMs need DHCP") {
		t.Fatalf("Create error = %v", err)
	}
}

func TestManagerFallsBackToSSHTmpfs(t *testing.T) {
	h := newHarness(t)
	h.injectErr = errors.New("guest init has no memory-file support")
	s := h.create(t, TransportAuto)
	if s.State != StateReady || s.InjectedVia != TransportSSH {
		t.Fatalf("session = %s via %q: %s", s.State, s.InjectedVia, s.Error)
	}
	for _, name := range []string{"'secrets.sh'", "'secrets.env'"} {
		if !strings.Contains(h.guest.stdin[name], testToken) {
			t.Fatalf("%s not injected over SSH: %v", name, h.guest.stdin)
		}
	}
	if types := strings.Join(h.auditTypes(s.ID), ","); !strings.Contains(types, "secrets.transport_fallback") {
		t.Fatalf("fallback not audited: %s", types)
	}
}

func TestManagerExplicitVSockFailureFailsSession(t *testing.T) {
	h := newHarness(t)
	h.injectErr = errors.New("no memory-file support")
	s := h.create(t, TransportVSock)
	if s.State != StateFailed || !strings.Contains(s.Error, "vsock injection") {
		t.Fatalf("session = %s: %s", s.State, s.Error)
	}
	if len(h.guest.stdin) != 0 {
		t.Fatal("explicit vsock transport fell back to SSH")
	}
}

func TestManagerReplacesFailedSession(t *testing.T) {
	h := newHarness(t)
	h.guest.installFail = "copilot installation did not produce copilot on ubuntu's PATH /home/ubuntu/.local/bin:/usr/local/bin:/usr/bin:/bin"
	failed := h.create(t, "")
	if failed.State != StateFailed || !strings.Contains(failed.Error, "agent install exited with status 1: "+h.guest.installFail) {
		t.Fatalf("first session = %s: %s", failed.State, failed.Error)
	}
	h.guest.mu.Lock()
	h.guest.installFail = ""
	h.guest.mu.Unlock()

	s := h.create(t, "")
	if s.State != StateReady || s.ID == failed.ID {
		t.Fatalf("replacement = %s (%s): %s", s.ID, s.State, s.Error)
	}
	if _, err := h.m.Session(failed.ID); err == nil {
		t.Fatal("failed session was kept")
	}
	if len(h.stopped) != 1 || h.stopped[0] != "agent-demo" || len(h.deleted) != 1 || h.deleted[0] != "agent-demo" {
		t.Fatalf("failed VM was not removed: stopped=%v deleted=%v", h.stopped, h.deleted)
	}
	if _, err := os.Stat(h.m.sessionDir(failed.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed session dir remains: %v", err)
	}
	var reason any
	for _, e := range h.m.Audit(failed.ID, 0) {
		if e.Type == "session.deleted" {
			reason = e.Data["reason"]
		}
	}
	if reason != "replaced by a new session after a failed creation" {
		t.Fatalf("replacement not audited: %v", h.auditTypes(failed.ID))
	}
}

func TestManagerReplacesFailedSessionOnce(t *testing.T) {
	h := newHarness(t)
	h.guest.installFail = "copilot is not installed"
	failed := h.create(t, "")
	if failed.State != StateFailed {
		t.Fatalf("first session = %s: %s", failed.State, failed.Error)
	}
	h.guest.mu.Lock()
	h.guest.installFail = ""
	h.guest.mu.Unlock()
	gate := make(chan struct{})
	h.mu.Lock()
	h.stopGate = gate
	h.mu.Unlock()

	req := CreateRequest{Name: "demo", Agents: []string{"copilot"}, Payload: map[string]any{"base_disk": "ubuntu-agentic"}}
	first := make(chan error, 1)
	go func() {
		_, err := h.m.Create("web:a", req)
		first <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		stopping := len(h.stopped) > 0
		h.mu.Unlock()
		if stopping {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("replacement did not stop the failed VM")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// A second create while the first is replacing the session must not
	// delete the VM again or call the replacement's VM an orphan.
	if _, err := h.m.Create("web:b", req); err == nil || !strings.Contains(err.Error(), "already being removed; retry shortly") {
		t.Fatalf("concurrent create error = %v", err)
	}
	close(gate)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.Create("web:b", req); err == nil || !strings.Contains(err.Error(), `agent session "demo" already exists`) {
		t.Fatalf("create after replacement error = %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.stopped) != 1 || len(h.deleted) != 1 {
		t.Fatalf("failed VM removed more than once: stopped=%v deleted=%v", h.stopped, h.deleted)
	}
}

func TestManagerExplainsNameConflicts(t *testing.T) {
	h := newHarness(t)
	ready := h.create(t, "")
	_, err := h.m.Create("web:test", CreateRequest{
		Name: "demo", Agents: []string{"copilot"}, Payload: map[string]any{"base_disk": "ubuntu-agentic"},
	})
	if err == nil || !strings.Contains(err.Error(), `agent session "demo" already exists (`+ready.ID+", ready)") ||
		!strings.Contains(err.Error(), "kubevmctl agent delete demo") {
		t.Fatalf("existing session error = %v", err)
	}

	h.mu.Lock()
	h.started["agent-orphan"] = true
	h.mu.Unlock()
	_, err = h.m.Create("web:test", CreateRequest{
		Name: "orphan", Agents: []string{"copilot"}, Payload: map[string]any{"base_disk": "ubuntu-agentic"},
	})
	if err == nil || !strings.Contains(err.Error(), "VM agent-orphan already exists (registered) but no agent session owns it") ||
		!strings.Contains(err.Error(), "kubevmctl delete agent-orphan") {
		t.Fatalf("orphan VM error = %v", err)
	}
	if len(h.stopped) != 0 || len(h.deleted) != 0 {
		t.Fatalf("conflicting VMs were removed: stopped=%v deleted=%v", h.stopped, h.deleted)
	}
	if got := orphanVMError("agent-x", "stopped").Error(); !strings.Contains(got, "(stopped)") ||
		!strings.Contains(got, "delete it (kubevmctl delete agent-x)") || strings.Contains(got, "kubevmctl stop") {
		t.Fatalf("stopped orphan error = %s", got)
	}
}

func TestManagerCancelsRunningPrompt(t *testing.T) {
	h := newHarness(t)
	s := h.create(t, "")
	it, err := h.m.Prompt("cli:tester", PromptRequest{Session: s.ID, Agent: "copilot", Prompt: "wait forever"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.guest.running:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt did not start")
	}
	if err := h.m.CancelPrompt("cli:tester", s.ID, it.ID); err != nil {
		t.Fatal(err)
	}
	if _, final := waitPrompt(t, h.m, s.ID, it.ID); final.State != PromptCancelled {
		t.Fatalf("interaction = %+v", final)
	}
	cancelled := false
	for _, cmd := range h.guest.commands {
		cancelled = cancelled || strings.Contains(cmd, "'cancel' '"+it.ID+"'")
	}
	if !cancelled {
		t.Fatal("guest process group was not signalled")
	}
}

func TestDispatchRejectsUnknownFields(t *testing.T) {
	h := newHarness(t)
	_, err := h.m.Dispatch("cli:tester", "session.create", map[string]any{"op": "session.create", "actor": "x", "name": "demo", "bogus": true})
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("err = %v", err)
	}
	if _, err := h.m.Dispatch("cli:tester", "nope", nil); err == nil {
		t.Fatal("unknown op accepted")
	}
}
