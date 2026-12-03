// Package agentic provisions VMs with AI coding agents, injects API keys from
// an encrypted vault, relays prompts over SSH and keeps a hash-chained audit.
package agentic

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kube-vm/control"
	"kube-vm/pkg/agentic/egress"
	"kube-vm/pkg/guestconfig"
	"kube-vm/pkg/memfile"
)

const (
	StateProvisioning = "provisioning"
	StateReady        = "ready"
	StateFailed       = "failed"
	StateStopped      = "stopped"

	TransportAuto  = "auto"
	TransportVSock = "vsock"
	TransportSSH   = "ssh"

	helperPath     = "/run/kube-vm-agent/kube-vm-agent"
	vsockSecretDir = "/etc/kube-vm-agent"
	defaultVSock   = 1024
	sessionsFile   = "sessions.json"
	maxSessions    = 64
)

var (
	sessionNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$`)
	sshUserPattern     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	hostKeyPattern     = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	repositoryPattern  = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]+)?/[A-Za-z0-9._~/%+-]+$`)
	workdirPattern     = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
)

var phaseLabels = []struct{ name, label string }{
	{"start_vm", "Start VM"},
	{"protect_memory", "Protect memory"},
	{"ssh", "Connect over SSH"},
	{"bootstrap", "Bootstrap guest helper"},
	{"install", "Install agents"},
	{"inject", "Inject API keys"},
	{"services", "Start services"},
	{"ready", "Ready"},
}

// EgressController is the runtime egress filter of one VM.
type EgressController interface {
	Policy() egress.Policy
	SetPolicy(egress.Policy) error
	Decisions() []egress.Decision
	Stats() egress.Stats
	Active() bool
}

// Backend is the VM daemon surface the manager drives.
type Backend struct {
	Start         func(uid string, payload map[string]any) (string, error)
	Examine       func(uid string) (control.VMDetails, error)
	Shutdown      func(uid string) error
	Delete        func(uid string) error
	ProtectMemory func(uid string) error
	VSockSocket   func(uid string) string
	// Egress returns the VM's filter, or nil when it has none.
	Egress func(uid string) EgressController
}

// Options configures a Manager.
type Options struct {
	Dir     string
	Backend Backend
	Dial    GuestDialer
	Inject  func(ctx context.Context, backend, path string, data []byte, mode, owner, group uint32) error
	Logger  *slog.Logger
}

// SecretBinding maps a vault key to the environment variable agents read.
type SecretBinding struct {
	Name        string `json:"name"`
	Env         string `json:"env"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Phase is one provisioning step.
type Phase struct {
	Name       string     `json:"name"`
	Label      string     `json:"label"`
	State      string     `json:"state"`
	Detail     string     `json:"detail,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Session is one agent VM and its prompt history.
type Session struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	VMUID             string          `json:"vm_uid"`
	Agents            []string        `json:"agents"`
	State             string          `json:"state"`
	Phase             string          `json:"phase,omitempty"`
	Phases            []Phase         `json:"phases"`
	Error             string          `json:"error,omitempty"`
	SSHUser           string          `json:"ssh_user"`
	GuestIP           string          `json:"guest_ip,omitempty"`
	HostKey           string          `json:"host_key,omitempty"`
	SecretTransport   string          `json:"secret_transport"`
	InjectedVia       string          `json:"injected_via,omitempty"`
	SecretsInjectedAt *time.Time      `json:"secrets_injected_at,omitempty"`
	Secrets           []SecretBinding `json:"secrets"`
	Egress            egress.Policy   `json:"egress"`
	ProtectMemory     bool            `json:"protect_memory"`
	Install           string          `json:"install"`
	Repository        string          `json:"repository,omitempty"`
	Workdir           string          `json:"workdir,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	Interactions      []Interaction   `json:"interactions"`
	Payload           map[string]any  `json:"payload,omitempty"`
}

// CreateRequest describes a new agent VM.
type CreateRequest struct {
	Name            string          `json:"name"`
	Agents          []string        `json:"agents"`
	Payload         map[string]any  `json:"payload"`
	SSHUser         string          `json:"ssh_user"`
	Secrets         []SecretBinding `json:"secrets"`
	SecretTransport string          `json:"secret_transport"`
	ProtectMemory   bool            `json:"protect_memory"`
	Egress          egress.Policy   `json:"egress"`
	Install         string          `json:"install"`
	HostKey         string          `json:"host_key"`
	Repository      string          `json:"repository"`
	Workdir         string          `json:"workdir"`
}

// Overview is the agentic landing data.
type Overview struct {
	Catalog  []Agent             `json:"catalog"`
	Sessions []Session           `json:"sessions"`
	Secrets  []Secret            `json:"secrets"`
	Presets  map[string][]string `json:"presets"`
}

// EgressStatus is the live egress view of a session.
type EgressStatus struct {
	Active    bool              `json:"active"`
	Policy    egress.Policy     `json:"policy"`
	Decisions []egress.Decision `json:"decisions"`
	Stats     egress.Stats      `json:"stats"`
}

type runtime struct {
	ctx       context.Context
	cancel    context.CancelFunc
	busy      bool
	deleting  bool          // a deleteSession call owns the session; guarded by Manager.mu
	done      chan struct{} // closed when provisioning returns
	guestMu   sync.Mutex
	guest     Guest
	uid, gid  uint32
	valuesMu  sync.Mutex
	values    map[string][]byte // secret name -> injected value, for redaction
	plog      *logFile
	queue     []string
	working   bool
	prompts   map[string]*runningPrompt
	modelsMu  sync.Mutex
	models    map[string]ModelList // agent -> last listing
	modelsGen uint64               // bumped when injected keys change
}

// Manager owns agent sessions, the vault and the audit log.
type Manager struct {
	mu       sync.Mutex
	dir      string
	backend  Backend
	dial     GuestDialer
	inject   func(ctx context.Context, backend, path string, data []byte, mode, owner, group uint32) error
	logger   *slog.Logger
	vault    *Vault
	audit    *AuditLog
	sessions map[string]*Session
	rt       map[string]*runtime
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	egressCh chan egressEvent
	seen     map[string]time.Time
	now      func() time.Time
}

type egressEvent struct {
	uid      string
	decision egress.Decision
}

// NewManager opens the vault, audit log and saved sessions in opts.Dir.
func NewManager(opts Options) (*Manager, error) {
	if opts.Dir == "" {
		return nil, errors.New("agentic: state directory is required")
	}
	if opts.Backend.Start == nil || opts.Backend.Examine == nil {
		return nil, errors.New("agentic: backend Start and Examine are required")
	}
	if err := ensurePrivateDir(opts.Dir); err != nil {
		return nil, err
	}
	vault, err := OpenVault(opts.Dir)
	if err != nil {
		return nil, err
	}
	audit, err := OpenAuditLog(opts.Dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		dir: opts.Dir, backend: opts.Backend, dial: opts.Dial, inject: opts.Inject, logger: opts.Logger,
		vault: vault, audit: audit, sessions: map[string]*Session{}, rt: map[string]*runtime{},
		ctx: ctx, cancel: cancel, egressCh: make(chan egressEvent, 256), seen: map[string]time.Time{},
		now: func() time.Time { return time.Now().UTC() },
	}
	if m.dial == nil {
		m.dial = DialSSH
	}
	if m.inject == nil {
		m.inject = memfile.Inject
	}
	if m.logger == nil {
		m.logger = slog.Default()
	}
	if err := m.load(); err != nil {
		audit.Close()
		cancel()
		return nil, err
	}
	m.wg.Add(1)
	go m.egressLoop()
	return m, nil
}

// Close stops background work. Running VMs are left to the daemon.
func (m *Manager) Close() error {
	m.cancel()
	m.mu.Lock()
	for _, r := range m.rt {
		r.cancel()
		r.closeGuest()
	}
	m.mu.Unlock()
	m.wg.Wait()
	return m.audit.Close()
}

func (r *runtime) closeGuest() {
	r.guestMu.Lock()
	defer r.guestMu.Unlock()
	if r.guest != nil {
		r.guest.Close()
		r.guest = nil
	}
}

func newID(prefix string) string {
	b := make([]byte, 6)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}

func (m *Manager) sessionDir(id string) string { return filepath.Join(m.dir, "sessions", id) }

func (m *Manager) load() error {
	raw, err := readPrivateFile(filepath.Join(m.dir, sessionsFile), 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc struct {
		Version  int        `json:"version"`
		Sessions []*Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 1 {
		return errors.New("agentic sessions file is corrupt or from an unsupported version")
	}
	now := m.now()
	for _, s := range doc.Sessions {
		if s == nil || s.ID == "" || ValidateSecretName(s.ID) != nil {
			continue
		}
		if s.State == StateProvisioning {
			s.State, s.Error = StateFailed, "provisioning was interrupted by a daemon restart"
		}
		if _, err := m.backend.Examine(s.VMUID); err != nil && s.State == StateReady {
			s.State = StateStopped
		}
		for i := range s.Interactions {
			if it := &s.Interactions[i]; it.State == PromptQueued || it.State == PromptRunning {
				it.State, it.Error, it.FinishedAt = PromptInterrupted, "interrupted by a daemon restart", &now
			}
		}
		m.sessions[s.ID] = s
		m.rt[s.ID] = m.newRuntime(s)
	}
	return nil
}

func (m *Manager) newRuntime(s *Session) *runtime {
	ctx, cancel := context.WithCancel(m.ctx)
	r := &runtime{ctx: ctx, cancel: cancel, values: map[string][]byte{}, prompts: map[string]*runningPrompt{}}
	// Rebuild redaction from the vault so output after a restart stays clean.
	for _, b := range s.Secrets {
		if value, _, err := m.vault.reveal(b.Name); err == nil {
			r.values[b.Name] = value
		}
	}
	return r
}

func (m *Manager) saveLocked() error {
	doc := struct {
		Version  int        `json:"version"`
		Sessions []*Session `json:"sessions"`
	}{Version: 1}
	for _, s := range m.sessions {
		doc.Sessions = append(doc.Sessions, s)
	}
	slices.SortFunc(doc.Sessions, func(a, b *Session) int { return a.CreatedAt.Compare(b.CreatedAt) })
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(m.dir, sessionsFile), raw)
}

func (m *Manager) persist() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.saveLocked(); err != nil {
		m.logger.Warn("agentic: saving sessions failed", "err", err)
	}
}

func (m *Manager) record(session, actor, typ string, data map[string]any) {
	if _, err := m.audit.Append(session, actor, typ, data); err != nil {
		m.logger.Error("agentic: audit append failed", "type", typ, "err", err)
	}
}

// Overview returns the catalog, sessions, vault metadata and presets.
func (m *Manager) Overview() Overview {
	return Overview{Catalog: Catalog(), Sessions: m.Sessions(), Secrets: m.vault.List(), Presets: Presets}
}

// Sessions returns snapshots of all sessions, newest first.
func (m *Manager) Sessions() []Session {
	m.refreshStates()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Session, 0, len(m.sessions))
	for id := range m.sessions {
		out = append(out, m.snapshotLocked(id))
	}
	slices.SortFunc(out, func(a, b Session) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out
}

// Session returns one session snapshot.
func (m *Manager) Session(id string) (Session, error) {
	m.refreshStates()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[id] == nil {
		return Session{}, fmt.Errorf("agent session %q not found", id)
	}
	return m.snapshotLocked(id), nil
}

// refreshStates marks ready sessions whose VM has stopped.
func (m *Manager) refreshStates() {
	m.mu.Lock()
	var ready []*Session
	for _, s := range m.sessions {
		if s.State == StateReady {
			ready = append(ready, s)
		}
	}
	m.mu.Unlock()
	for _, s := range ready {
		details, err := m.backend.Examine(s.VMUID)
		if err == nil && details.State != "stopped" {
			continue
		}
		m.mu.Lock()
		if s.State == StateReady {
			s.State, s.UpdatedAt = StateStopped, m.now()
			if r := m.rt[s.ID]; r != nil {
				go r.closeGuest()
			}
			m.saveLocked()
		}
		m.mu.Unlock()
		m.record(s.ID, "system", "session.stopped", map[string]any{"vm_uid": s.VMUID})
	}
}

func (m *Manager) snapshotLocked(id string) Session {
	s := *m.sessions[id]
	s.Agents = slices.Clone(s.Agents)
	s.Phases = slices.Clone(s.Phases)
	s.Secrets = slices.Clone(s.Secrets)
	s.Egress.Domains = slices.Clone(s.Egress.Domains)
	s.Interactions = slices.Clone(s.Interactions)
	s.Payload = nil
	if r := m.rt[id]; r != nil {
		for i := range s.Interactions {
			if p := r.prompts[s.Interactions[i].ID]; p != nil {
				s.Interactions[i].OutputBytes = p.counter.Load()
			}
		}
	}
	return s
}

func (m *Manager) lookup(id string) (*Session, *runtime, error) {
	s := m.sessions[id]
	if s == nil {
		return nil, nil, fmt.Errorf("agent session %q not found", id)
	}
	return s, m.rt[id], nil
}

// PutSecret creates or rotates a vault key.
func (m *Manager) PutSecret(actor, name, env, description string, value []byte) (Secret, error) {
	secret, rotated, err := m.vault.Put(name, env, description, value)
	if err != nil {
		return Secret{}, err
	}
	typ := "secret.created"
	if rotated {
		typ = "secret.rotated"
	}
	m.record("", actor, typ, map[string]any{"name": name, "env": env, "fingerprint": secret.Fingerprint, "length": secret.Length})
	return secret, nil
}

// DeleteSecret removes a vault key. Injected copies stay until re-injection.
func (m *Manager) DeleteSecret(actor, name string) error {
	m.mu.Lock()
	var users []string
	for _, s := range m.sessions {
		if s.State == StateProvisioning && slices.ContainsFunc(s.Secrets, func(b SecretBinding) bool { return b.Name == name }) {
			users = append(users, s.Name)
		}
	}
	m.mu.Unlock()
	if len(users) > 0 {
		return fmt.Errorf("secret %q is being injected by %s; retry when provisioning finishes", name, strings.Join(users, ", "))
	}
	secret, err := m.vault.Delete(name)
	if err != nil {
		return err
	}
	m.record("", actor, "secret.deleted", map[string]any{"name": name, "env": secret.Env, "fingerprint": secret.Fingerprint})
	return nil
}

// Secrets lists vault metadata.
func (m *Manager) Secrets() []Secret { return m.vault.List() }

func validateWorkdir(dir string) error {
	if dir == "" {
		return nil
	}
	if !workdirPattern.MatchString(dir) || path.Clean(dir) != dir || slices.Contains(strings.Split(dir, "/"), "..") || dir == "/" {
		return errors.New("workdir must be a clean path of letters, digits, '.', '_', '-' and '/'")
	}
	return nil
}

func validateRepository(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !repositoryPattern.MatchString(raw) {
		return errors.New("repository must be an https:// URL without credentials, query or fragment")
	}
	return nil
}

// gitHosts returns the repository's host when git-setup does not already
// cover it (github.com always is).
func gitHosts(repository string) []string {
	u, err := url.Parse(repository)
	if err != nil || u.Host == "" || strings.EqualFold(u.Host, "github.com") {
		return nil
	}
	return []string{strings.ToLower(u.Host)}
}

// prepareNetwork forces a single NAT interface so the manager can reach the
// guest over SSH and the egress filter covers all guest traffic.
func prepareNetwork(payload map[string]any, policy egress.Policy) error {
	if v, ok := payload["switch"].(bool); ok && v && policy.Mode == egress.ModeAllowlist {
		return errors.New("an egress allowlist cannot be combined with the VM switch")
	}
	tap, _ := payload["tap"].(string)
	if strings.TrimSpace(tap) != "" {
		return errors.New("agent VMs use NAT networking; remove tap from the configuration")
	}
	nics, hasNICs := payload["nics"]
	if !hasNICs || nics == nil {
		delete(payload, "nics")
		payload["nat"] = true
		return nil
	}
	rows, ok := nics.([]any)
	if !ok {
		raw, _ := json.Marshal(nics)
		if json.Unmarshal(raw, &rows) != nil {
			return errors.New("nics must be an array")
		}
	}
	if len(rows) != 1 {
		return errors.New("agent VMs support exactly one NAT network interface")
	}
	row, _ := rows[0].(map[string]any)
	if nat, _ := row["nat"].(bool); !nat {
		return errors.New("agent VMs require a NAT network interface")
	}
	if sw, _ := row["switch"].(bool); sw && policy.Mode == egress.ModeAllowlist {
		return errors.New("an egress allowlist cannot be combined with the VM switch")
	}
	return nil
}

func policyMap(p egress.Policy) map[string]any {
	domains := make([]any, len(p.Domains))
	for i, d := range p.Domains {
		domains[i] = d
	}
	return map[string]any{"mode": p.Mode, "domains": domains, "allow_private": p.AllowPrivate}
}

// Create validates req, starts provisioning in the background and returns
// the new session.
func (m *Manager) Create(actor string, req CreateRequest) (Session, error) {
	if !sessionNamePattern.MatchString(req.Name) {
		return Session{}, errors.New("name must be 1-42 lowercase letters, digits or hyphens")
	}
	if len(req.Agents) == 0 {
		return Session{}, errors.New("select at least one agent")
	}
	agents := slices.Clone(req.Agents)
	slices.Sort(agents)
	if len(slices.Compact(slices.Clone(agents))) != len(agents) {
		return Session{}, errors.New("agents must not repeat")
	}
	for _, id := range agents {
		if _, ok := lookupAgent(id); !ok {
			return Session{}, fmt.Errorf("unknown agent %q", id)
		}
	}
	if req.SSHUser == "" {
		req.SSHUser = "ubuntu"
	}
	if !sshUserPattern.MatchString(req.SSHUser) {
		return Session{}, errors.New("ssh_user must be a valid Linux user name")
	}
	switch req.SecretTransport {
	case "":
		req.SecretTransport = TransportAuto
	case TransportAuto, TransportVSock, TransportSSH:
	default:
		return Session{}, errors.New("secret_transport must be auto, vsock or ssh")
	}
	switch req.Install {
	case "":
		req.Install = "missing"
	case "missing", "always", "never":
	default:
		return Session{}, errors.New("install must be missing, always or never")
	}
	if req.HostKey != "" && !hostKeyPattern.MatchString(req.HostKey) {
		return Session{}, errors.New("host_key must be an SSH SHA256 fingerprint")
	}
	if err := validateRepository(req.Repository); err != nil {
		return Session{}, err
	}
	if req.Workdir == "" && req.Repository != "" {
		req.Workdir = strings.TrimSuffix(path.Base(req.Repository), ".git")
	}
	if err := validateWorkdir(req.Workdir); err != nil {
		return Session{}, err
	}
	policy, err := egress.NormalizePolicy(req.Egress)
	if err != nil {
		return Session{}, err
	}
	var bindings []SecretBinding
	seenEnv := map[string]bool{}
	for _, b := range req.Secrets {
		secret, ok := m.vault.Get(b.Name)
		if !ok {
			return Session{}, fmt.Errorf("vault key %q not found", b.Name)
		}
		if b.Env == "" {
			b.Env = secret.Env
		}
		if err := ValidateEnvName(b.Env); err != nil {
			return Session{}, err
		}
		if seenEnv[b.Env] {
			return Session{}, fmt.Errorf("%s is bound more than once", b.Env)
		}
		seenEnv[b.Env] = true
		bindings = append(bindings, SecretBinding{Name: b.Name, Env: b.Env, Fingerprint: secret.Fingerprint})
	}
	if len(bindings) > 32 {
		return Session{}, errors.New("at most 32 keys can be injected")
	}
	payload, err := clonePayload(req.Payload)
	if err != nil {
		return Session{}, err
	}
	if base, _ := payload["base_disk"].(string); strings.TrimSpace(base) == "" {
		return Session{}, errors.New("payload.base_disk is required: agent VMs boot a library base disk")
	}
	if snapshot, ok := payload["snapshot"]; ok {
		path, isString := snapshot.(string)
		if !isString || strings.TrimSpace(path) != "" {
			return Session{}, errors.New("agent sessions cannot restore snapshots")
		}
		delete(payload, "snapshot")
	}
	for _, key := range []string{"provision", "ssh_access", "egress", "uid"} {
		delete(payload, key)
	}
	if err := prepareNetwork(payload, policy); err != nil {
		return Session{}, err
	}
	guestCfg, err := guestconfig.FromPayload(payload["guest_config"])
	if err != nil {
		return Session{}, err
	}
	if guestCfg.HasNonDHCPInterfaces() {
		return Session{}, errors.New("guest_config: agent VMs need DHCP on their NAT interface; remove static or link-only interface settings")
	}
	payload["ssh_access"] = map[string]any{"user": req.SSHUser}
	payload["egress"] = policyMap(policy)
	if req.SecretTransport != TransportSSH {
		// clonePayload round-trips JSON, so numbers are float64.
		if port, _ := payload["vsock"].(float64); port == 0 {
			payload["vsock"] = defaultVSock
		}
		req.ProtectMemory = true
	}
	uid := "agent-" + req.Name
	if err := m.replaceFailed(actor, req.Name); err != nil {
		return Session{}, err
	}
	if details, err := m.backend.Examine(uid); err == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, other := range m.sessions {
			if other.Name == req.Name {
				// A concurrent create took the name after replaceFailed.
				return Session{}, sessionExistsError(other)
			}
		}
		return Session{}, orphanVMError(uid, details.State)
	}
	now := m.now()
	s := &Session{
		ID: newID("as-"), Name: req.Name, VMUID: uid, Agents: agents, State: StateProvisioning,
		SSHUser: req.SSHUser, HostKey: req.HostKey, SecretTransport: req.SecretTransport, Secrets: bindings,
		Egress: policy, ProtectMemory: req.ProtectMemory, Install: req.Install, Repository: req.Repository,
		Workdir: req.Workdir, CreatedAt: now, UpdatedAt: now, Interactions: []Interaction{}, Payload: payload,
	}
	for _, p := range phaseLabels {
		s.Phases = append(s.Phases, Phase{Name: p.name, Label: p.label, State: "pending"})
	}
	if s.Secrets == nil {
		s.Secrets = []SecretBinding{}
	}
	m.mu.Lock()
	if len(m.sessions) >= maxSessions {
		m.mu.Unlock()
		return Session{}, fmt.Errorf("at most %d agent sessions are supported", maxSessions)
	}
	for _, other := range m.sessions {
		if other.Name == req.Name {
			m.mu.Unlock()
			return Session{}, sessionExistsError(other)
		}
	}
	if err := os.MkdirAll(filepath.Join(m.sessionDir(s.ID), "prompts"), 0o700); err != nil {
		m.mu.Unlock()
		return Session{}, err
	}
	plog, err := createLog(filepath.Join(m.sessionDir(s.ID), "provision.log"))
	if err != nil {
		m.mu.Unlock()
		return Session{}, err
	}
	r := m.newRuntime(s)
	r.plog, r.busy, r.done = plog, true, make(chan struct{})
	m.sessions[s.ID], m.rt[s.ID] = s, r
	err = m.saveLocked()
	snapshot := m.snapshotLocked(s.ID)
	m.mu.Unlock()
	if err != nil {
		m.logger.Warn("agentic: saving sessions failed", "err", err)
	}
	names := make([]any, len(bindings))
	for i, b := range bindings {
		names[i] = map[string]any{"name": b.Name, "env": b.Env, "fingerprint": b.Fingerprint}
	}
	m.record(s.ID, actor, "session.created", map[string]any{
		"name": s.Name, "vm_uid": uid, "agents": agents, "transport": s.SecretTransport, "install": s.Install,
		"egress": policyMap(policy), "secrets": names, "repository": s.Repository, "ssh_user": s.SSHUser,
	})
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.provision(s.ID, actor)
	}()
	return snapshot, nil
}

// replaceFailed removes an earlier session of the same name whose creation
// failed, with its VM and storage, so the name can be reused. Sessions in
// any other state keep their name.
func (m *Manager) replaceFailed(actor, name string) error {
	m.mu.Lock()
	var prior *Session
	for _, s := range m.sessions {
		if s.Name == name {
			prior = s
			break
		}
	}
	if prior == nil {
		m.mu.Unlock()
		return nil
	}
	if prior.State != StateFailed {
		err := sessionExistsError(prior)
		m.mu.Unlock()
		return err
	}
	id, uid, cause := prior.ID, prior.VMUID, prior.Error
	m.mu.Unlock()
	m.logger.Info("agentic: replacing failed session", "session", id, "vm", uid)
	if err := m.deleteSession(actor, id, map[string]any{"reason": "replaced by a new session after a failed creation", "error": cause}); err != nil {
		if errors.Is(err, errDeleting) {
			return fmt.Errorf("agent session %q failed earlier and is already being removed; retry shortly", name)
		}
		m.mu.Lock()
		_, remains := m.sessions[id]
		m.mu.Unlock()
		if !remains {
			// A concurrent delete finished first; Create re-checks the name.
			return nil
		}
		return fmt.Errorf("agent session %q failed earlier and its VM %s could not be removed: %w", name, uid, err)
	}
	return nil
}

func sessionExistsError(s *Session) error {
	return fmt.Errorf("agent session %q already exists (%s, %s); delete it first (kubevmctl agent delete %s) or choose another name", s.Name, s.ID, s.State, s.Name)
}

func orphanVMError(uid, state string) error {
	remove := fmt.Sprintf("stop and delete it (kubevmctl stop %s, then kubevmctl delete %s)", uid, uid)
	if state == "stopped" {
		remove = fmt.Sprintf("delete it (kubevmctl delete %s)", uid)
	}
	if state == "" {
		state = "registered"
	}
	return fmt.Errorf("VM %s already exists (%s) but no agent session owns it; %s or choose another session name", uid, state, remove)
}

func clonePayload(in map[string]any) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("payload is required")
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, errors.New("payload must be JSON")
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// logf writes a timestamped provisioning line.
func (m *Manager) logf(r *runtime, format string, args ...any) {
	if r.plog == nil {
		return
	}
	line := m.now().Format("15:04:05") + " " + fmt.Sprintf(format, args...) + "\n"
	r.redactor().Writer(r.plog).Write([]byte(line))
}

func (r *runtime) redactor() *Redactor {
	r.valuesMu.Lock()
	defer r.valuesMu.Unlock()
	return NewRedactor(r.values)
}

func (r *runtime) addValues(values map[string][]byte) {
	r.valuesMu.Lock()
	defer r.valuesMu.Unlock()
	for name, value := range values {
		r.values[name] = value
	}
}

// setPhase transitions a phase and returns false if provisioning was cancelled.
func (m *Manager) setPhase(id, phase, state, detail string) {
	m.mu.Lock()
	s := m.sessions[id]
	if s == nil {
		m.mu.Unlock()
		return
	}
	now := m.now()
	for i := range s.Phases {
		p := &s.Phases[i]
		if p.Name != phase {
			continue
		}
		p.State, p.Detail = state, detail
		if state == "running" {
			p.StartedAt, p.FinishedAt = &now, nil
			s.Phase = phase
		} else {
			if p.StartedAt == nil {
				p.StartedAt = &now
			}
			p.FinishedAt = &now
		}
	}
	s.UpdatedAt = now
	m.saveLocked()
	m.mu.Unlock()
	if state != "running" {
		m.record(id, "system", "session.phase", map[string]any{"phase": phase, "state": state, "detail": detail})
	}
}

func (m *Manager) fail(id, phase string, err error) {
	m.mu.Lock()
	s, r := m.sessions[id], m.rt[id]
	if s == nil {
		m.mu.Unlock()
		return
	}
	msg := r.redactor().String(err.Error())
	s.State, s.Error, s.UpdatedAt = StateFailed, msg, m.now()
	m.saveLocked()
	m.mu.Unlock()
	m.setPhase(id, phase, "failed", msg)
	m.logf(r, "ERROR: %s", msg)
	m.record(id, "system", "session.failed", map[string]any{"phase": phase, "error": msg})
}

func (s *Session) privileged() string {
	if s.SSHUser == "root" {
		return ""
	}
	return "sudo -n "
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func helperCommand(s *Session, root bool, args ...string) string {
	var b strings.Builder
	if root {
		b.WriteString(s.privileged())
	}
	b.WriteString(helperPath)
	for _, a := range args {
		b.WriteString(" ")
		b.WriteString(shellQuote(a))
	}
	return b.String()
}

const bootstrapScript = `set -eu
d=/run/kube-vm-agent
install -d -m 0711 "$d"
if ! awk -v p="$d" '$5 == p { f = 1 } END { exit !f }' /proc/self/mountinfo; then
	mount -t tmpfs -o mode=0711,size=16m,nosuid,nodev kube-vm-agent "$d"
fi
chmod 0711 "$d"
t=$(mktemp "$d/.helper.XXXXXX")
cat >"$t"
chmod 0755 "$t"
mv -f "$t" "$d/kube-vm-agent"
echo "helper installed on private tmpfs $d"
`

// guestFor returns a connected guest, dialing with the pinned host key.
func (m *Manager) guestFor(ctx context.Context, id string) (Guest, error) {
	m.mu.Lock()
	s, r, err := m.lookup(id)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	user, pinned, uid := s.SSHUser, s.HostKey, s.VMUID
	m.mu.Unlock()
	r.guestMu.Lock()
	defer r.guestMu.Unlock()
	if r.guest != nil {
		return r.guest, nil
	}
	details, err := m.backend.Examine(uid)
	if err != nil {
		return nil, err
	}
	if details.NATGuestIP == "" {
		return nil, errors.New("the agent VM has no NAT guest address")
	}
	if details.SSHPrivateKey == "" {
		return nil, errors.New("the agent VM has no generated SSH key; it must be started with ssh_access")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	guest, err := m.dial(dialCtx, guestAddress(details.NATGuestIP), user, []byte(details.SSHPrivateKey), pinned)
	if err != nil {
		return nil, err
	}
	r.guest = guest
	return guest, nil
}

// run executes a guest command, dropping the cached connection on transport
// errors so the next call reconnects.
func (m *Manager) run(ctx context.Context, id, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	guest, err := m.guestFor(ctx, id)
	if err != nil {
		return -1, err
	}
	code, err := guest.Run(ctx, cmd, stdin, out)
	if err != nil && ctx.Err() == nil {
		m.mu.Lock()
		r := m.rt[id]
		m.mu.Unlock()
		if r != nil {
			r.guestMu.Lock()
			if r.guest == guest {
				r.guest.Close()
				r.guest = nil
			}
			r.guestMu.Unlock()
		}
	}
	return code, err
}

func (m *Manager) runChecked(ctx context.Context, id string, r *runtime, what, cmd string, stdin io.Reader, out io.Writer) error {
	w := r.redactor().Writer(r.plog)
	var sink io.Writer = w
	if out != nil {
		sink = io.MultiWriter(w, out)
	}
	code, err := m.run(ctx, id, cmd, stdin, sink)
	w.Flush()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if code != 0 {
		return fmt.Errorf("%s exited with status %d", what, code)
	}
	return nil
}

func (m *Manager) provision(id, actor string) {
	m.mu.Lock()
	s, r := m.sessions[id], m.rt[id]
	payload, uid := s.Payload, s.VMUID
	transport, protect := s.SecretTransport, s.ProtectMemory
	m.mu.Unlock()
	ctx := r.ctx
	defer func() {
		m.mu.Lock()
		plog := r.plog
		r.plog, r.busy = nil, false
		m.mu.Unlock()
		plog.Close()
		close(r.done)
	}()

	m.setPhase(id, "start_vm", "running", "")
	m.logf(r, "Starting VM %s", uid)
	if _, err := m.backend.Start(uid, payload); err != nil {
		m.fail(id, "start_vm", err)
		return
	}
	m.setPhase(id, "start_vm", "done", uid)

	if protect {
		m.setPhase(id, "protect_memory", "running", "")
		if m.backend.ProtectMemory == nil {
			m.fail(id, "protect_memory", errors.New("memory protection is not available"))
			return
		}
		if err := m.backend.ProtectMemory(uid); err != nil {
			if transport != TransportAuto {
				m.fail(id, "protect_memory", err)
				return
			}
			m.logf(r, "Memory protection unavailable (%v); keys will use SSH tmpfs", err)
			m.setTransport(id, TransportSSH)
			m.setPhase(id, "protect_memory", "skipped", "unavailable: "+err.Error())
		} else {
			m.logf(r, "Guest RAM locked against host swap")
			m.setPhase(id, "protect_memory", "done", "RAM locked")
		}
	} else {
		m.setPhase(id, "protect_memory", "skipped", "not requested")
	}

	m.setPhase(id, "ssh", "running", "")
	details, err := m.backend.Examine(uid)
	if err == nil && details.NATGuestIP == "" {
		err = errors.New("the agent VM has no NAT guest address")
	}
	if err != nil {
		m.fail(id, "ssh", err)
		return
	}
	m.mu.Lock()
	s.GuestIP = details.NATGuestIP
	pinned := s.HostKey
	m.mu.Unlock()
	m.logf(r, "Waiting for SSH on %s as %s", guestAddress(details.NATGuestIP), s.SSHUser)
	readyCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	guest, err := m.dial(readyCtx, guestAddress(details.NATGuestIP), s.SSHUser, []byte(details.SSHPrivateKey), pinned)
	cancel()
	if err != nil {
		m.fail(id, "ssh", err)
		return
	}
	r.guestMu.Lock()
	r.guest = guest
	r.guestMu.Unlock()
	if pinned == "" {
		m.mu.Lock()
		s.HostKey = guest.HostKey()
		m.mu.Unlock()
		m.record(id, "system", "ssh.hostkey_pinned", map[string]any{"fingerprint": guest.HostKey(), "address": details.NATGuestIP})
	}
	m.logf(r, "SSH connected; host key %s", guest.HostKey())
	m.setPhase(id, "ssh", "done", guest.HostKey())

	m.setPhase(id, "bootstrap", "running", "")
	if s.SSHUser != "root" {
		if err := m.runChecked(ctx, id, r, "passwordless sudo check", "sudo -n true", nil, nil); err != nil {
			m.fail(id, "bootstrap", fmt.Errorf("%s needs passwordless sudo: %w", s.SSHUser, err))
			return
		}
	}
	stepCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err = m.runChecked(stepCtx, id, r, "bootstrap", s.privileged()+"sh -c "+shellQuote(bootstrapScript), strings.NewReader(string(guestHelper)), nil)
	if err == nil {
		var setup strings.Builder
		err = m.runChecked(stepCtx, id, r, "guest setup", helperCommand(s, true, "setup", s.SSHUser), nil, &setup)
		if err == nil {
			err = m.parseSetup(id, setup.String())
		}
	}
	cancel()
	if err != nil {
		m.fail(id, "bootstrap", err)
		return
	}
	m.setPhase(id, "bootstrap", "done", helperPath)

	if err := m.installAgents(ctx, id, r, actor); err != nil {
		m.fail(id, "install", err)
		return
	}

	if len(s.Secrets) == 0 {
		m.setPhase(id, "inject", "skipped", "no keys bound")
	} else {
		m.setPhase(id, "inject", "running", "")
		via, err := m.injectSecrets(ctx, id, r, "system")
		if err != nil {
			m.fail(id, "inject", err)
			return
		}
		m.setPhase(id, "inject", "done", "via "+via)
	}

	m.setPhase(id, "services", "running", "")
	stepCtx, cancel = context.WithTimeout(ctx, 15*time.Minute)
	err = m.startServices(stepCtx, id, r)
	if err == nil {
		// git authenticates with the bound GitHub token for pulls and pushes,
		// including the clone below.
		err = m.runChecked(stepCtx, id, r, "git setup", helperCommand(s, false, append([]string{"git-setup"}, gitHosts(s.Repository)...)...), nil, nil)
	}
	if err == nil && s.Repository != "" {
		m.logf(r, "Cloning %s into %s", s.Repository, s.Workdir)
		err = m.runChecked(stepCtx, id, r, "git clone", helperCommand(s, false, "clone", s.Repository, s.Workdir), nil, nil)
	}
	cancel()
	if err != nil {
		m.fail(id, "services", err)
		return
	}
	m.setPhase(id, "services", "done", "")

	m.mu.Lock()
	s.State, s.Phase, s.Error, s.UpdatedAt = StateReady, "ready", "", m.now()
	s.Payload = nil
	via := s.InjectedVia
	m.mu.Unlock()
	m.setPhase(id, "ready", "done", "")
	m.logf(r, "Agent VM ready")
	m.record(id, "system", "session.ready", map[string]any{"vm_uid": uid, "guest_ip": details.NATGuestIP, "injected_via": via})
}

func (m *Manager) setTransport(id, transport string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		s.SecretTransport = transport
	}
}

func (m *Manager) parseSetup(id, out string) error {
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "uid=") {
			continue
		}
		var uid, gid uint64
		var err error
		for _, field := range strings.Fields(line) {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "uid":
				uid, err = strconv.ParseUint(value, 10, 32)
			case "gid":
				gid, err = strconv.ParseUint(value, 10, 32)
			}
			if err != nil {
				return errors.New("guest setup returned an invalid uid/gid")
			}
		}
		m.mu.Lock()
		if r := m.rt[id]; r != nil {
			r.uid, r.gid = uint32(uid), uint32(gid)
		}
		m.mu.Unlock()
		return nil
	}
	return errors.New("guest setup did not report the SSH user's uid/gid")
}

// installAgents runs the guest installer, temporarily widening an allowlist
// with the agents' installer domains and auditing both changes.
func (m *Manager) installAgents(ctx context.Context, id string, r *runtime, actor string) error {
	m.mu.Lock()
	s := m.sessions[id]
	agents, mode, uid, user, repository := slices.Clone(s.Agents), s.Install, s.VMUID, s.SSHUser, s.Repository
	m.mu.Unlock()
	m.setPhase(id, "install", "running", "")
	var filter EgressController
	if m.backend.Egress != nil {
		filter = m.backend.Egress(uid)
	}
	if mode != "never" && filter != nil {
		original := filter.Policy()
		if original.Mode == egress.ModeAllowlist {
			var added []string
			for _, d := range domainsFor(agents, true) {
				if ok, _ := original.Allows(d); !ok {
					added = append(added, d)
				}
			}
			if len(added) > 0 {
				widened := original
				widened.Domains = append(slices.Clone(original.Domains), added...)
				if normalized, err := egress.NormalizePolicy(widened); err == nil && filter.SetPolicy(normalized) == nil {
					m.logf(r, "Temporarily allowing installer domains: %s", strings.Join(added, ", "))
					m.record(id, "system", "egress.policy_updated", map[string]any{"reason": "install: temporarily allowed " + strings.Join(added, ", "), "domains": added})
					defer func() {
						if err := filter.SetPolicy(original); err != nil {
							m.logf(r, "ERROR: restoring egress policy: %v", err)
							return
						}
						m.logf(r, "Restored egress allowlist")
						m.record(id, "system", "egress.policy_updated", map[string]any{"reason": "install finished: restored allowlist", "domains": original.Domains})
					}()
				}
			}
		}
	}
	stepCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	args := []string{"install", user, mode}
	if repository != "" {
		// The repository is cloned with git, so the install fails without it.
		args = append(args, "--require-git")
	}
	args = append(args, agents...)
	var out strings.Builder
	if err := m.runChecked(stepCtx, id, r, "agent install", helperCommand(s, true, args...), nil, &out); err != nil {
		if reason := helperError(out.String()); reason != "" {
			return fmt.Errorf("%w: %s", err, r.redactor().String(reason))
		}
		return err
	}
	var versions []string
	for _, line := range strings.Split(out.String(), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[1] == "installed" {
			if _, ok := lookupAgent(fields[0]); ok || fields[0] == "git" {
				versions = append(versions, line)
			}
		}
	}
	m.setPhase(id, "install", "done", strings.Join(versions, "; "))
	return nil
}

// helperError returns the last error the guest helper reported, if any.
func helperError(output string) string {
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if reason, ok := strings.CutPrefix(line, "kube-vm-agent: "); ok && !strings.HasPrefix(reason, "warning:") {
			return reason
		}
	}
	return ""
}

func (m *Manager) startServices(ctx context.Context, id string, r *runtime) error {
	m.mu.Lock()
	s := m.sessions[id]
	args := append([]string{"start", s.SSHUser}, s.Agents...)
	m.mu.Unlock()
	return m.runChecked(ctx, id, r, "start services", helperCommand(s, true, args...), nil, nil)
}

func renderSecrets(bindings []SecretBinding, values map[string][]byte) (shell, env []byte) {
	var sh, ev strings.Builder
	sh.WriteString("# Injected by kube-vm agentic; memory-only.\n")
	for _, b := range bindings {
		v := string(values[b.Name])
		sh.WriteString("export " + b.Env + "=" + shellQuote(v) + "\n")
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`").Replace(v)
		ev.WriteString(b.Env + `="` + escaped + "\"\n")
	}
	return []byte(sh.String()), []byte(ev.String())
}

// injectSecrets writes the bound keys into the guest and returns the
// transport used. Existing copies are wiped first.
func (m *Manager) injectSecrets(ctx context.Context, id string, r *runtime, actor string) (string, error) {
	m.mu.Lock()
	s := m.sessions[id]
	bindings := slices.Clone(s.Secrets)
	transport, uid := s.SecretTransport, s.VMUID
	owner, group := r.uid, r.gid
	m.mu.Unlock()
	values := map[string][]byte{}
	for _, b := range bindings {
		value, _, err := m.vault.reveal(b.Name)
		if err != nil {
			return "", err
		}
		values[b.Name] = value
	}
	// Redact before anything that might echo a value.
	r.addValues(values)
	// Provider model lists depend on the keys.
	r.forgetModels()
	shellFile, envFile := renderSecrets(bindings, values)
	stepCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := m.runChecked(stepCtx, id, r, "wipe previous keys", helperCommand(s, true, "wipe"), nil, nil); err != nil {
		return "", err
	}
	via := TransportSSH
	if transport != TransportSSH {
		err := m.injectVSock(stepCtx, uid, owner, group, shellFile, envFile)
		if err == nil {
			via = TransportVSock
			m.logf(r, "Injected %d key(s) as kube-vm-init memory files under %s", len(bindings), vsockSecretDir)
		} else if transport == TransportVSock {
			return "", fmt.Errorf("vsock injection: %w", err)
		} else {
			m.logf(r, "vsock injection unavailable (%v); falling back to SSH tmpfs", err)
			m.record(id, actor, "secrets.transport_fallback", map[string]any{"from": TransportVSock, "to": TransportSSH, "reason": err.Error()})
			// A partial vsock injection may have mounted one file.
			if err := m.runChecked(stepCtx, id, r, "wipe partial keys", helperCommand(s, true, "wipe"), nil, nil); err != nil {
				return "", err
			}
		}
	}
	if via == TransportSSH {
		for name, data := range map[string][]byte{"secrets.sh": shellFile, "secrets.env": envFile} {
			if err := m.runChecked(stepCtx, id, r, "inject "+name, helperCommand(s, true, "inject-stdin", s.SSHUser, name), strings.NewReader(string(data)), nil); err != nil {
				return "", err
			}
		}
		m.logf(r, "Injected %d key(s) over SSH into the /run/kube-vm-agent tmpfs", len(bindings))
	}
	now := m.now()
	m.mu.Lock()
	s.InjectedVia, s.SecretsInjectedAt, s.UpdatedAt = via, &now, now
	for i := range s.Secrets {
		if secret, ok := m.vault.Get(s.Secrets[i].Name); ok {
			s.Secrets[i].Fingerprint = secret.Fingerprint
		}
	}
	m.saveLocked()
	m.mu.Unlock()
	names := make([]any, len(bindings))
	for i, b := range bindings {
		names[i] = b.Name
	}
	m.record(id, actor, "secrets.injected", map[string]any{"transport": via, "names": names, "count": len(bindings)})
	return via, nil
}

func (m *Manager) injectVSock(ctx context.Context, uid string, owner, group uint32, shellFile, envFile []byte) error {
	if m.backend.VSockSocket == nil {
		return errors.New("vsock is not available")
	}
	if m.backend.ProtectMemory != nil {
		if err := m.backend.ProtectMemory(uid); err != nil {
			return fmt.Errorf("protect memory: %w", err)
		}
	}
	socket := m.backend.VSockSocket(uid)
	for name, data := range map[string][]byte{"secrets.sh": shellFile, "secrets.env": envFile} {
		if err := m.inject(ctx, socket, vsockSecretDir+"/"+name, data, 0o400, owner, group); err != nil {
			return err
		}
	}
	return nil
}

// Inject re-injects the session's keys (for example after rotation) and
// restarts agent services so they read the new values.
func (m *Manager) Inject(actor, id string) (Session, error) {
	m.mu.Lock()
	s, r, err := m.lookup(id)
	if err == nil && s.State != StateReady {
		err = fmt.Errorf("agent session is %s; keys can only be injected when it is ready", s.State)
	}
	if err == nil && r.busy {
		err = errors.New("agent session is busy")
	}
	if err == nil && len(s.Secrets) == 0 {
		err = errors.New("no keys are bound to this session")
	}
	if err != nil {
		m.mu.Unlock()
		return Session{}, err
	}
	r.busy = true
	if r.plog == nil {
		r.plog, err = createLog(filepath.Join(m.sessionDir(id), "provision.log"))
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		r.busy = false
		if r.plog != nil {
			r.plog.Close()
			r.plog = nil
		}
		m.mu.Unlock()
	}()
	if err != nil {
		return Session{}, err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Minute)
	defer cancel()
	m.logf(r, "Re-injecting keys requested by %s", actor)
	if _, err := m.injectSecrets(ctx, id, r, actor); err != nil {
		return Session{}, err
	}
	if err := m.startServices(ctx, id, r); err != nil {
		return Session{}, err
	}
	return m.Session(id)
}

// ProvisionLog returns provisioning output from offset.
func (m *Manager) ProvisionLog(id string, offset int64) (string, int64, bool, error) {
	m.mu.Lock()
	s, r, err := m.lookup(id)
	var live *logFile
	var done bool
	if err == nil {
		live, done = r.plog, s.State != StateProvisioning && r.plog == nil
	}
	m.mu.Unlock()
	if err != nil {
		return "", 0, false, err
	}
	logPath := filepath.Join(m.sessionDir(id), "provision.log")
	data, next, err := readLog(logPath, offset, done)
	if err == nil && data == "" && live != nil {
		select {
		case <-live.wait():
		case <-time.After(time.Second):
		}
		data, next, err = readLog(logPath, offset, done)
	}
	return data, next, done && data == "", err
}

// Egress returns the live egress status of a session.
func (m *Manager) Egress(id string) (EgressStatus, error) {
	m.mu.Lock()
	s, _, err := m.lookup(id)
	var policy egress.Policy
	var uid string
	if err == nil {
		policy, uid = s.Egress, s.VMUID
	}
	m.mu.Unlock()
	if err != nil {
		return EgressStatus{}, err
	}
	status := EgressStatus{Policy: policy, Decisions: []egress.Decision{}}
	if m.backend.Egress != nil {
		if filter := m.backend.Egress(uid); filter != nil {
			status.Active, status.Policy, status.Stats = filter.Active(), filter.Policy(), filter.Stats()
			if d := filter.Decisions(); d != nil {
				status.Decisions = d
			}
		}
	}
	return status, nil
}

// SetEgress replaces the session's egress policy at runtime.
func (m *Manager) SetEgress(actor, id string, policy egress.Policy) (egress.Policy, error) {
	normalized, err := egress.NormalizePolicy(policy)
	if err != nil {
		return egress.Policy{}, err
	}
	m.mu.Lock()
	s, _, err := m.lookup(id)
	if err == nil && s.State == StateProvisioning {
		err = errors.New("wait for provisioning to finish before changing egress")
	}
	var uid string
	var previous egress.Policy
	if err == nil {
		uid, previous = s.VMUID, s.Egress
	}
	m.mu.Unlock()
	if err != nil {
		return egress.Policy{}, err
	}
	var filter EgressController
	if m.backend.Egress != nil {
		filter = m.backend.Egress(uid)
	}
	if filter != nil {
		if err := filter.SetPolicy(normalized); err != nil {
			return egress.Policy{}, err
		}
	}
	m.mu.Lock()
	s.Egress, s.UpdatedAt = normalized, m.now()
	m.saveLocked()
	m.mu.Unlock()
	m.record(id, actor, "egress.policy_updated", map[string]any{
		"reason": "policy replaced", "mode": normalized.Mode, "domains": normalized.Domains,
		"allow_private": normalized.AllowPrivate, "previous_domains": previous.Domains, "live": filter != nil,
	})
	return normalized, nil
}

// RecordEgress is the daemon hook for filter decisions. Denials are audited,
// de-duplicated per host and kind per minute.
func (m *Manager) RecordEgress(uid string, d egress.Decision) {
	if d.Allowed {
		return
	}
	select {
	case m.egressCh <- egressEvent{uid, d}:
	default:
	}
}

func (m *Manager) egressLoop() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case ev := <-m.egressCh:
			m.mu.Lock()
			var sid string
			for _, s := range m.sessions {
				if s.VMUID == ev.uid {
					sid = s.ID
				}
			}
			key := sid + "|" + ev.decision.Kind + "|" + ev.decision.Host
			last, dup := m.seen[key]
			now := m.now()
			if dup && now.Sub(last) < time.Minute {
				m.mu.Unlock()
				continue
			}
			m.seen[key] = now
			if len(m.seen) > 4096 {
				for k, t := range m.seen {
					if now.Sub(t) >= time.Minute {
						delete(m.seen, k)
					}
				}
			}
			m.mu.Unlock()
			if sid != "" {
				m.record(sid, "system", "egress.denied", map[string]any{"kind": ev.decision.Kind, "host": ev.decision.Host, "reason": ev.decision.Reason, "vm_uid": ev.uid})
			}
		}
	}
}

// Delete stops the VM, removes it and forgets the session. Audit records
// are retained.
func (m *Manager) Delete(actor, id string) error { return m.deleteSession(actor, id, nil) }

var errDeleting = errors.New("agent session is already being deleted")

func (m *Manager) deleteSession(actor, id string, details map[string]any) (err error) {
	m.mu.Lock()
	s, r, err := m.lookup(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if r.deleting {
		m.mu.Unlock()
		return errDeleting
	}
	// Claim the session so a concurrent delete or replacement cannot remove
	// the agent-NAME VM of a session created after this one is gone.
	r.deleting = true
	uid := s.VMUID
	r.cancel()
	m.mu.Unlock()
	defer func() {
		if err != nil {
			m.mu.Lock()
			r.deleting = false
			m.mu.Unlock()
		}
	}()
	if r.done != nil {
		// Start is not cancellable; wait so a VM launched by an in-flight
		// provision is stopped rather than orphaned.
		select {
		case <-r.done:
		case <-time.After(3 * time.Minute):
			return errors.New("provisioning did not stop; retry deletion")
		}
	}
	r.closeGuest()
	if _, err := m.backend.Examine(uid); err == nil {
		if m.backend.Shutdown != nil {
			if err := m.backend.Shutdown(uid); err != nil {
				return fmt.Errorf("stop VM: %w", err)
			}
		}
	}
	if m.backend.Delete != nil {
		deadline := time.Now().Add(90 * time.Second)
		for {
			err := m.backend.Delete(uid)
			if err == nil || strings.Contains(err.Error(), "unknown uid") {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("delete VM: %w", err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	m.mu.Lock()
	delete(m.sessions, id)
	delete(m.rt, id)
	m.saveLocked()
	m.mu.Unlock()
	os.RemoveAll(m.sessionDir(id))
	record := map[string]any{"name": s.Name, "vm_uid": uid}
	for key, value := range details {
		record[key] = value
	}
	m.record(id, actor, "session.deleted", record)
	return nil
}

// Audit returns recent audit events, optionally for one session.
func (m *Manager) Audit(session string, limit int) []Event { return m.audit.Events(session, limit) }

// VerifyAudit checks the audit hash chain on disk.
func (m *Manager) VerifyAudit() VerifyResult { return m.audit.Verify() }
