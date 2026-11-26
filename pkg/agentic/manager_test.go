package agentic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kube-vm/control"
)

const testToken = "ghp_testtoken0123456789"

type fakeGuest struct {
	mu       sync.Mutex
	commands []string
	stdin    map[string]string
	prompts  []string
	running  chan struct{}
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
		io.WriteString(out, "copilot installed 1.0.0\n")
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
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{dir: t.TempDir(), guest: &fakeGuest{running: make(chan struct{})}}
	started := map[string]bool{}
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
			Shutdown:      func(string) error { return nil },
			Delete:        func(string) error { return nil },
			ProtectMemory: func(string) error { return nil },
			VSockSocket:   func(uid string) string { return "/run/kube-vm/" + uid + ".vsock" },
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
	s, err := h.m.Create("web:test", CreateRequest{
		Name: "demo", Agents: []string{"copilot"}, SecretTransport: transport,
		Secrets: []SecretBinding{{Name: "copilot"}},
		Payload: map[string]any{"base_disk": "ubuntu-agentic", "mem": 4096, "snapshot": ""},
	})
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
