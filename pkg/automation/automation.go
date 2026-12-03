// Package automation provisions ordered groups of VMs and runs SSH commands.
package automation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"kube-vm/control"
)

type Command struct {
	Script  string `json:"script"`
	Capture string `json:"capture,omitempty"`
}

type Step struct {
	Name              string         `json:"name"`
	Template          string         `json:"template"`
	Count             int            `json:"count"`
	Overrides         map[string]any `json:"overrides,omitempty"`
	User              string         `json:"user"`
	Host              string         `json:"host,omitempty"`
	Port              int            `json:"port,omitempty"`
	HostKey           string         `json:"host_key,omitempty"`
	AcceptNewHostKey  bool           `json:"accept_new_host_key,omitempty"`
	ReadyTimeoutSec   int            `json:"ready_timeout_sec,omitempty"`
	CommandTimeoutSec int            `json:"command_timeout_sec,omitempty"`
	Commands          []Command      `json:"commands"`
}

type Definition struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Steps []Step `json:"steps"`
}

type Node struct {
	UID     string   `json:"uid"`
	Step    string   `json:"step"`
	Status  string   `json:"status"`
	Outputs []string `json:"outputs"`
}

type Run struct {
	ID         string            `json:"id"`
	Definition Definition        `json:"definition"`
	Status     string            `json:"status"`
	Error      string            `json:"error,omitempty"`
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt *time.Time        `json:"finished_at,omitempty"`
	Nodes      []Node            `json:"nodes"`
	Variables  map[string]string `json:"variables"`
}

type Backend struct {
	Templates func() []map[string]any
	Start     func(string, map[string]any) (string, error)
	Examine   func(string) (control.VMDetails, error)
}

type state struct {
	Definitions []Definition `json:"definitions"`
	Runs        []Run        `json:"runs"`
}

type Manager struct {
	mu      sync.Mutex
	ctx     context.Context
	path    string
	backend Backend
	state   state
	cancel  context.CancelFunc
	execute func(context.Context, Step, string, control.VMDetails, map[string]string, func(string) error) error
}

var identifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)
var reference = regexp.MustCompile(`\{\{([a-zA-Z][a-zA-Z0-9_.-]*)\}\}`)

func New(ctx context.Context, path string, backend Backend) (*Manager, error) {
	m := &Manager{ctx: ctx, path: path, backend: backend, execute: executeSSH}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("automation store must be a regular file accessible only by its owner")
		}
		if err := json.Unmarshal(data, &m.state); err != nil {
			return nil, fmt.Errorf("load automations: %w", err)
		}
		for i := range m.state.Runs {
			r := &m.state.Runs[i]
			if r.Status == "running" {
				now := time.Now().UTC()
				r.Status, r.Error, r.FinishedAt = "interrupted", "daemon restarted; commands were not replayed", &now
			}
		}
		if err := m.persist(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func Validate(d Definition) error {
	if d.ID != "" && !identifier.MatchString(d.ID) {
		return errors.New("invalid automation ID")
	}
	if strings.TrimSpace(d.Name) == "" || len(d.Name) > 200 || len(d.Steps) == 0 || len(d.Steps) > 64 {
		return errors.New("name and 1-64 ordered steps are required")
	}
	available := map[string]bool{"run.id": true}
	names := map[string]bool{}
	total := 0
	for _, s := range d.Steps {
		total += s.Count
		if !identifier.MatchString(s.Name) || s.Name == "vm" || s.Name == "run" || names[s.Name] || s.Template == "" || s.Count < 1 || total > 64 || strings.TrimSpace(s.User) == "" {
			return errors.New("steps need unique names, templates, SSH users and positive counts (at most 64 VMs)")
		}
		names[s.Name] = true
		if s.Port < 0 || s.Port > 65535 || s.ReadyTimeoutSec < 0 || s.ReadyTimeoutSec > 3600 || s.CommandTimeoutSec < 0 || s.CommandTimeoutSec > 86400 {
			return errors.New("invalid SSH port or timeout")
		}
		if s.HostKey == "" && !s.AcceptNewHostKey {
			return errors.New("provide an SSH host-key fingerprint or explicitly accept a new host key")
		}
		if s.HostKey != "" && !strings.HasPrefix(s.HostKey, "SHA256:") {
			return errors.New("host_key must be a SHA256 SSH fingerprint")
		}
		for _, key := range []string{"uid", "snapshot", "ssh_access", "provision", "block", "cow_overlay"} {
			if _, exists := s.Overrides[key]; exists {
				return fmt.Errorf("override %q is not reusable; use a template with base_disk", key)
			}
		}
		local := make(map[string]bool, len(available)+2)
		for k := range available {
			local[k] = true
		}
		local["vm.uid"], local["vm.index"], local["vm.ip"] = true, true, true
		local["vm.mac"] = true
		bootVariables := make(map[string]bool, len(local))
		for k, v := range local {
			if k != "vm.ip" {
				bootVariables[k] = v
			}
		}
		if err := visitStrings(s.Overrides, func(value string) (string, error) {
			return value, checkReferences(value, bootVariables)
		}); err != nil {
			return err
		}
		if err := checkReferences(s.Host, local); err != nil {
			return err
		}
		if len(s.Commands) == 0 || len(s.Commands) > 128 {
			return errors.New("each step needs 1-128 commands")
		}
		captures := map[string]bool{}
		for _, c := range s.Commands {
			if strings.TrimSpace(c.Script) == "" || len(c.Script) > 65536 {
				return errors.New("command must contain 1-65536 bytes")
			}
			if err := checkReferences(c.Script, local); err != nil {
				return err
			}
			if c.Capture != "" {
				if !identifier.MatchString(c.Capture) || c.Capture == "ip" || c.Capture == "uid" || captures[c.Capture] {
					return errors.New("capture names must be unique identifiers within a step")
				}
				captures[c.Capture] = true
				local[s.Name+"."+c.Capture] = true
			}
		}
		for k := range local {
			if strings.HasPrefix(k, s.Name+".") {
				available[k] = true
			}
		}
		available[s.Name+".ip"], available[s.Name+".uid"] = true, true
	}
	return nil
}

func checkReferences(text string, available map[string]bool) error {
	for _, match := range reference.FindAllStringSubmatch(text, -1) {
		if !available[match[1]] {
			return fmt.Errorf("unknown or forward variable %q", match[1])
		}
	}
	return nil
}

func expand(text string, values map[string]string) (string, error) {
	var missing string
	result := reference.ReplaceAllStringFunc(text, func(s string) string {
		key := s[2 : len(s)-2]
		value, ok := values[key]
		if !ok {
			missing = key
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("variable %q is unavailable", missing)
	}
	return result, nil
}

func visitStrings(value any, visit func(string) (string, error)) error {
	switch value := value.(type) {
	case map[string]any:
		for k, item := range value {
			if text, ok := item.(string); ok {
				expanded, err := visit(text)
				if err != nil {
					return err
				}
				value[k] = expanded
			} else if err := visitStrings(item, visit); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range value {
			if text, ok := item.(string); ok {
				expanded, err := visit(text)
				if err != nil {
					return err
				}
				value[i] = expanded
			} else if err := visitStrings(item, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func clone[T any](value T) T {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out
}

func (m *Manager) List() ([]Definition, []Run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clone(m.state.Definitions), clone(m.state.Runs)
}

func (m *Manager) Save(d Definition) (Definition, error) {
	if err := Validate(d); err != nil {
		return d, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	before := clone(m.state)
	if d.ID == "" {
		d.ID = fmt.Sprintf("automation-%d", time.Now().UnixNano())
	}
	found := false
	for i, old := range m.state.Definitions {
		if old.ID == d.ID {
			m.state.Definitions[i], found = clone(d), true
			break
		}
	}
	if !found {
		m.state.Definitions = append(m.state.Definitions, clone(d))
	}
	if err := m.persist(); err != nil {
		m.state = before
		return d, err
	}
	return d, nil
}

func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, d := range m.state.Definitions {
		if d.ID == id {
			before := clone(m.state)
			m.state.Definitions = append(m.state.Definitions[:i], m.state.Definitions[i+1:]...)
			if err := m.persist(); err != nil {
				m.state = before
				return err
			}
			return nil
		}
	}
	return errors.New("automation not found")
}

func (m *Manager) Start(id string) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return Run{}, errors.New("an automation is already running")
	}
	var d Definition
	for _, item := range m.state.Definitions {
		if item.ID == id {
			d = clone(item)
		}
	}
	if d.ID == "" {
		return Run{}, errors.New("automation not found")
	}
	if err := Validate(d); err != nil {
		return Run{}, err
	}
	// Resolve all templates before creating any VM.
	payloads := make([]map[string]any, len(d.Steps))
	templateMACs := make([][]string, len(d.Steps))
	catalog := m.backend.Templates()
	for i, s := range d.Steps {
		for _, item := range catalog {
			if item["id"] == s.Template && item["source"] == "template" {
				if payload, ok := item["payload"].(map[string]any); ok {
					payloads[i] = clone(payload)
				}
			}
		}
		if payloads[i] == nil {
			return Run{}, fmt.Errorf("template %q not found", s.Template)
		}
		templateMACs[i] = payloadMACs(payloads[i])
		for k, v := range s.Overrides {
			payloads[i][k] = clone(v)
		}
		base, _ := payloads[i]["base_disk"].(string)
		if strings.TrimSpace(base) == "" || payloads[i]["snapshot"] != nil && payloads[i]["snapshot"] != "" {
			return Run{}, fmt.Errorf("template %q needs base_disk and no snapshot", s.Template)
		}
		if !emptyBlockPaths(payloads[i]["block"]) {
			return Run{}, fmt.Errorf("template %q contains block paths; use only base_disk for automation storage", s.Template)
		}
		// Every node gets a fresh private overlay; never reuse template block paths.
		delete(payloads[i], "block")
		delete(payloads[i], "cow_base")
		delete(payloads[i], "cow_overlay")
		delete(payloads[i], "provision")
		payloads[i]["ssh_access"] = map[string]any{"user": s.User}
		// Overrides may hold {{vm.*}} variables that only expand per node.
		if _, overridden := s.Overrides["guest_config"]; !overridden {
			if err := prepareGuestConfig(clone(payloads[i]), s, 1, nil); err != nil {
				return Run{}, fmt.Errorf("template %q: %w", s.Template, err)
			}
		}
	}
	r := Run{ID: fmt.Sprintf("run-%d", time.Now().UnixNano()), Definition: d, Status: "running", StartedAt: time.Now().UTC(), Variables: map[string]string{}, Nodes: []Node{}}
	r.Variables["run.id"] = r.ID
	m.state.Runs = append(m.state.Runs, r)
	if err := m.persist(); err != nil {
		m.state.Runs = m.state.Runs[:len(m.state.Runs)-1]
		return Run{}, err
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.cancel = cancel
	slog.Info("Automation run started", "run", r.ID, "automation", r.Definition.Name, "vms", len(payloads))
	go m.run(ctx, r, payloads, templateMACs)
	return clone(r), nil
}

func emptyBlockPaths(value any) bool {
	switch blocks := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(blocks) == ""
	case []any:
		for _, value := range blocks {
			if text, ok := value.(string); !ok || strings.TrimSpace(text) != "" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.state.Runs {
		if r.ID == id && r.Status == "running" && m.cancel != nil {
			m.cancel()
			return nil
		}
	}
	return errors.New("run is not active")
}

func (m *Manager) update(r Run) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.state.Runs {
		if m.state.Runs[i].ID == r.ID {
			m.state.Runs[i] = clone(r)
			return m.persist()
		}
	}
	return errors.New("run not found")
}

func (m *Manager) run(ctx context.Context, r Run, payloads []map[string]any, templateMACs [][]string) {
	err := m.provision(ctx, &r, payloads, templateMACs)
	now := time.Now().UTC()
	r.FinishedAt = &now
	r.Status = "succeeded"
	if err != nil {
		r.Status, r.Error = "failed", err.Error()
		if ctx.Err() != nil {
			r.Status = "cancelled"
		}
		if len(r.Nodes) > 0 && r.Nodes[len(r.Nodes)-1].Status != "succeeded" {
			r.Nodes[len(r.Nodes)-1].Status = r.Status
		}
	}
	if err := m.update(r); err != nil {
		r.Status, r.Error = "failed", "persist run: "+err.Error()
		m.mu.Lock()
		for i := range m.state.Runs {
			if m.state.Runs[i].ID == r.ID {
				m.state.Runs[i] = clone(r)
			}
		}
		m.mu.Unlock()
		slog.Error("Automation run state could not be persisted", "run", r.ID, "error", err)
	}
	switch r.Status {
	case "succeeded":
		slog.Info("Automation run succeeded", "run", r.ID, "duration", now.Sub(r.StartedAt))
	case "cancelled":
		slog.Info("Automation run cancelled", "run", r.ID)
	default:
		slog.Warn("Automation run failed", "run", r.ID, "error", r.Error)
	}
	m.mu.Lock()
	m.cancel()
	m.cancel = nil
	m.mu.Unlock()
}

func (m *Manager) provision(ctx context.Context, r *Run, payloads []map[string]any, templateMACs [][]string) error {
	for i, s := range r.Definition.Steps {
		for n := 1; n <= s.Count; n++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			hash := sha256.Sum256([]byte(fmt.Sprintf("%s-%s-%d", r.ID, s.Name, n)))
			uid := fmt.Sprintf("a%x", hash[:6])
			values := clone(r.Variables)
			values["vm.uid"], values["vm.index"] = uid, fmt.Sprint(n)
			values["vm.mac"] = fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", hash[0], hash[1], hash[2], hash[3], hash[4])
			payload := clone(payloads[i])
			freshNetwork(payload, s.Overrides, uid, values["vm.mac"])
			if err := visitStrings(payload, func(value string) (string, error) { return expand(value, values) }); err != nil {
				return err
			}
			if err := prepareGuestConfig(payload, s, n, templateMACs[i]); err != nil {
				return fmt.Errorf("%s: %w", uid, err)
			}
			r.Nodes = append(r.Nodes, Node{UID: uid, Step: s.Name, Status: "starting", Outputs: []string{}})
			node := &r.Nodes[len(r.Nodes)-1]
			if err := m.update(*r); err != nil {
				return err
			}
			if _, err := m.backend.Start(uid, payload); err != nil {
				return fmt.Errorf("%s: start: %w", uid, err)
			}
			node.Status = "ssh"
			if err := m.update(*r); err != nil {
				return err
			}
			vm, err := m.backend.Examine(uid)
			if err != nil {
				return fmt.Errorf("%s: examine: %w", uid, err)
			}
			values["vm.ip"] = vm.NATGuestIP
			if err := m.execute(ctx, s, uid, vm, values, func(output string) error {
				node.Outputs = append(node.Outputs, output)
				for k, v := range values {
					if strings.HasPrefix(k, s.Name+".") {
						r.Variables[k] = v
					}
				}
				return m.update(*r)
			}); err != nil {
				return fmt.Errorf("%s: %w", uid, err)
			}
			r.Variables[s.Name+".ip"], r.Variables[s.Name+".uid"] = values["vm.ip"], uid
			node.Status = "succeeded"
			if err := m.update(*r); err != nil {
				return err
			}
		}
	}
	return nil
}

func freshNetwork(payload, overrides map[string]any, uid, mac string) {
	if _, explicit := overrides["nics"]; !explicit {
		if nics, ok := payload["nics"].([]any); ok {
			for i, item := range nics {
				nic, ok := item.(map[string]any)
				if !ok {
					continue
				}
				hash := sha256.Sum256([]byte(fmt.Sprintf("%s-nic-%d", uid, i)))
				if configured, _ := nic["mac"].(string); configured != "" {
					nic["mac"] = fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", hash[0], hash[1], hash[2], hash[3], hash[4])
				}
				if tap, _ := nic["tap"].(string); tap != "" {
					nic["tap"] = fmt.Sprintf("t%x", hash[:6])
				}
			}
		}
	}
	if _, explicit := overrides["mac"]; !explicit {
		if configured, _ := payload["mac"].(string); configured != "" {
			payload["mac"] = mac
		}
	}
	if _, explicit := overrides["tap"]; !explicit {
		if tap, _ := payload["tap"].(string); tap != "" {
			payload["tap"] = "t" + uid[1:]
		}
	}
}

func (m *Manager) persist() error {
	if err := os.MkdirAll(filepath.Dir(m.path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(m.path), ".automations-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), m.path)
}
