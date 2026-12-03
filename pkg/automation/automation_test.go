package automation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/pkg/guestconfig"
)

func testDefinition() Definition {
	return Definition{Name: "Cluster", Steps: []Step{
		{Name: "control", Template: "linux", Count: 1, User: "root", AcceptNewHostKey: true, Commands: []Command{{Script: "init", Capture: "join"}, {Script: "verify {{control.join}}"}}},
		{Name: "members", Template: "linux", Count: 2, User: "root", AcceptNewHostKey: true, Commands: []Command{{Script: "{{control.join}} --control-plane"}}},
		{Name: "workers", Template: "linux", Count: 3, User: "root", AcceptNewHostKey: true, Commands: []Command{{Script: "{{control.join}}"}}},
	}}
}

func testBackend(start func(string, map[string]any) (string, error)) Backend {
	return Backend{
		Templates: func() []map[string]any {
			return []map[string]any{{"id": "linux", "source": "template", "payload": map[string]any{"base_disk": "linux.ext4", "nat": true}}}
		},
		Start: start,
		Examine: func(uid string) (control.VMDetails, error) {
			return control.VMDetails{UID: uid, NATGuestIP: "10.0.2.15"}, nil
		},
	}
}

func waitRun(t *testing.T, manager *Manager, id string) Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		active := manager.cancel != nil
		manager.mu.Unlock()
		_, runs := manager.List()
		for _, r := range runs {
			if r.ID == id && r.Status != "running" && !active {
				return r
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("run did not finish")
	return Run{}
}

func TestOrderedClusterAndReuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "automations.json")
	var events []string
	var uids []string
	catalog := map[string]any{"base_disk": "linux.ext4", "nat": true, "block": "", "cow_base": "", "cow_overlay": ""}
	backend := testBackend(func(uid string, payload map[string]any) (string, error) {
		uids = append(uids, uid)
		events = append(events, "start")
		if payload["ssh_access"].(map[string]any)["user"] != "root" || payload["base_disk"] != "linux.ext4" || payload["uid"] != nil || payload["block"] != nil {
			t.Errorf("invalid private boot payload: %#v", payload)
		}
		payload["mutated"] = true
		return uid, nil
	})
	backend.Templates = func() []map[string]any {
		return []map[string]any{{"id": "linux", "source": "template", "payload": catalog}}
	}
	manager, err := New(context.Background(), path, backend)
	if err != nil {
		t.Fatal(err)
	}
	manager.execute = func(ctx context.Context, s Step, uid string, vm control.VMDetails, values map[string]string, record func(string) error) error {
		events = append(events, s.Name)
		for _, c := range s.Commands {
			script, err := expand(c.Script, values)
			if err != nil {
				return err
			}
			if s.Name != "control" && !strings.HasPrefix(script, "kubeadm join ") {
				t.Errorf("join command not propagated: %s", script)
			}
			if c.Capture != "" {
				values[s.Name+"."+c.Capture] = "kubeadm join 10.0.2.15:6443 --token example"
			}
			if err := record(script); err != nil {
				return err
			}
		}
		return nil
	}
	d, err := manager.Save(testDefinition())
	if err != nil {
		t.Fatal(err)
	}
	first, err := manager.Start(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, manager, first.ID)
	want := []string{"start", "control", "start", "members", "start", "members", "start", "workers", "start", "workers", "start", "workers"}
	if finished.Status != "succeeded" || len(finished.Nodes) != 6 || !reflect.DeepEqual(events, want) {
		t.Fatalf("run=%#v events=%v", finished, events)
	}
	if catalog["mutated"] != nil || finished.Variables["control.join"] == "" {
		t.Fatalf("catalog mutated or output missing: %v", finished.Variables)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("store permissions: %v %v", info, err)
	}
	reopened, err := New(context.Background(), path, backend)
	if err != nil {
		t.Fatal(err)
	}
	definitions, runs := reopened.List()
	if len(definitions) != 1 || len(runs) != 1 || runs[0].Status != "succeeded" || runs[0].Variables["control.join"] != finished.Variables["control.join"] {
		t.Fatalf("state did not persist: %v %v", definitions, runs)
	}
	second, err := manager.Start(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r := waitRun(t, manager, second.ID); r.Status != "succeeded" {
		t.Fatal(r.Error)
	}
	seen := map[string]bool{}
	for _, uid := range uids {
		if seen[uid] || len(uid) > 15 {
			t.Fatalf("duplicate or overlong uid: %s", uid)
		}
		seen[uid] = true
	}
	// List results must not expose mutable state to callers.
	definitions[0].Steps[0].Commands[0].Script = "changed"
	actual, _ := reopened.List()
	if actual[0].Steps[0].Commands[0].Script != "init" {
		t.Fatal("List aliases store")
	}
}

func TestFailuresStopProvisioning(t *testing.T) {
	for _, failure := range []string{"start", "examine", "ssh"} {
		t.Run(failure, func(t *testing.T) {
			starts := 0
			backend := testBackend(func(uid string, _ map[string]any) (string, error) {
				starts++
				if failure == "start" {
					return "", errors.New("start failed")
				}
				return uid, nil
			})
			if failure == "examine" {
				backend.Examine = func(string) (control.VMDetails, error) { return control.VMDetails{}, errors.New("examine failed") }
			}
			m, err := New(context.Background(), filepath.Join(t.TempDir(), "store"), backend)
			if err != nil {
				t.Fatal(err)
			}
			m.execute = func(context.Context, Step, string, control.VMDetails, map[string]string, func(string) error) error {
				return errors.New("ssh failed")
			}
			d, _ := m.Save(testDefinition())
			r, err := m.Start(d.ID)
			if err != nil {
				t.Fatal(err)
			}
			r = waitRun(t, m, r.ID)
			if r.Status != "failed" || !strings.Contains(r.Error, failure) || starts != 1 || r.Nodes[0].Status != "failed" {
				t.Fatalf("run=%#v starts=%d", r, starts)
			}
		})
	}
}

func TestCancellationAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, err := New(ctx, path, testBackend(func(uid string, _ map[string]any) (string, error) { return uid, nil }))
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	var once sync.Once
	m.execute = func(ctx context.Context, _ Step, _ string, _ control.VMDetails, _ map[string]string, _ func(string) error) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	d, _ := m.Save(testDefinition())
	r, _ := m.Start(d.ID)
	<-entered
	if _, err := m.Start(d.ID); err == nil {
		t.Fatal("concurrent runs accepted")
	}
	restarted, err := New(context.Background(), path, m.backend)
	if err != nil {
		t.Fatal(err)
	}
	_, history := restarted.List()
	if history[0].Status != "interrupted" || history[0].FinishedAt == nil {
		t.Fatalf("restart replayed or lost active run: %#v", history)
	}
	if err := m.Cancel(r.ID); err != nil {
		t.Fatal(err)
	}
	if result := waitRun(t, m, r.ID); result.Status != "cancelled" || len(result.Nodes) != 1 {
		t.Fatalf("cancellation failed: %#v", result)
	}
	if err := m.Cancel(r.ID); err == nil {
		t.Fatal("finished run cancelled")
	}
	if err := m.Delete(d.ID); err != nil {
		t.Fatal(err)
	}
	defs, history := m.List()
	if len(defs) != 0 || len(history) != 1 {
		t.Fatal("deleting definition must retain history")
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]func(*Definition){
		"empty name":       func(d *Definition) { d.Name = "" },
		"empty steps":      func(d *Definition) { d.Steps = nil },
		"duplicate groups": func(d *Definition) { d.Steps[1].Name = "control" },
		"reserved group":   func(d *Definition) { d.Steps[0].Name = "vm" },
		"count":            func(d *Definition) { d.Steps[0].Count = 0 },
		"too many nodes":   func(d *Definition) { d.Steps[0].Count = 64 },
		"user":             func(d *Definition) { d.Steps[0].User = "" },
		"trust":            func(d *Definition) { d.Steps[0].AcceptNewHostKey = false },
		"fingerprint":      func(d *Definition) { d.Steps[0].HostKey = "invalid" },
		"port":             func(d *Definition) { d.Steps[0].Port = 65536 },
		"timeout":          func(d *Definition) { d.Steps[0].CommandTimeoutSec = 86401 },
		"empty script":     func(d *Definition) { d.Steps[0].Commands[0].Script = "" },
		"forward output":   func(d *Definition) { d.Steps[0].Commands[0].Script = "{{workers.join}}" },
		"unknown output":   func(d *Definition) { d.Steps[2].Commands[0].Script = "{{control.missing}}" },
		"unsafe override": func(d *Definition) {
			d.Steps[0].Overrides = map[string]any{"block": []any{"cow:base?overlay=existing"}}
		},
		"boot IP":          func(d *Definition) { d.Steps[0].Overrides = map[string]any{"cmdline": "{{vm.ip}}"} },
		"duplicate output": func(d *Definition) { d.Steps[0].Commands[1].Capture = "join" },
		"reserved output":  func(d *Definition) { d.Steps[0].Commands[0].Capture = "ip" },
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			d := testDefinition()
			modify(&d)
			if err := Validate(d); err == nil {
				t.Fatal("invalid definition accepted")
			}
		})
	}
	if _, err := expand("{{missing}}", map[string]string{}); err == nil {
		t.Fatal("missing variable silently substituted")
	}
	if result, err := expand("{{control.join}}", map[string]string{"control.join": "{{not.recursive}}"}); err != nil || result != "{{not.recursive}}" {
		t.Fatalf("expansion must be literal and single-pass: %q %v", result, err)
	}
}

func TestTemplatesWithEmptyBlockPaths(t *testing.T) {
	for _, blocks := range []any{nil, "", " \n\t", []string{}, []string{"", " \t"}} {
		t.Run(fmt.Sprintf("%#v", blocks), func(t *testing.T) {
			catalog := map[string]any{"base_disk": "linux.ext4", "block": blocks}
			starts := 0
			backend := testBackend(func(uid string, payload map[string]any) (string, error) {
				starts++
				if _, exists := payload["block"]; exists || payload["base_disk"] != "linux.ext4" {
					t.Errorf("invalid private boot payload: %#v", payload)
				}
				return uid, nil
			})
			backend.Templates = func() []map[string]any {
				return []map[string]any{{"id": "linux", "source": "template", "payload": catalog}}
			}
			m, err := New(context.Background(), filepath.Join(t.TempDir(), "store"), backend)
			if err != nil {
				t.Fatal(err)
			}
			m.execute = func(context.Context, Step, string, control.VMDetails, map[string]string, func(string) error) error {
				return nil
			}
			d, err := m.Save(testDefinition())
			if err != nil {
				t.Fatal(err)
			}
			r, err := m.Start(d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if result := waitRun(t, m, r.ID); result.Status != "succeeded" || starts != 6 {
				t.Fatalf("run=%#v starts=%d", result, starts)
			}
			if !reflect.DeepEqual(catalog["block"], blocks) {
				t.Fatal("template block field was mutated")
			}
		})
	}
}

func TestPreflightAndStoreFailures(t *testing.T) {
	for _, payload := range []map[string]any{
		{"base_disk": ""},
		{"base_disk": "base", "snapshot": "checkpoint"},
		{"base_disk": "base", "block": []any{"file:/shared"}},
		{"base_disk": "base", "block": "file:/shared"},
		{"base_disk": "base", "block": []any{"", "cow:/base?overlay=/shared"}},
		{"base_disk": "base", "block": []any{nil}},
		{"base_disk": "base", "block": map[string]any{}},
		{"base_disk": "base", "block": false},
	} {
		backend := testBackend(func(string, map[string]any) (string, error) { t.Fatal("preflight created a VM"); return "", nil })
		backend.Templates = func() []map[string]any {
			return []map[string]any{{"id": "linux", "source": "template", "payload": payload}}
		}

		m, _ := New(context.Background(), filepath.Join(t.TempDir(), "store"), backend)
		d, _ := m.Save(testDefinition())
		if _, err := m.Start(d.ID); err == nil {
			t.Fatalf("unsafe template accepted: %v", payload)
		}
	}
	path := filepath.Join(t.TempDir(), "parent", "store")
	m, _ := New(context.Background(), path, Backend{})
	if err := os.WriteFile(filepath.Dir(path), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Save(testDefinition()); err == nil {
		t.Fatal("failed save reported success")
	}
	definitions, _ := m.List()
	if len(definitions) != 0 {
		t.Fatal("failed save changed in-memory store")
	}
	for _, mode := range []os.FileMode{0600, 0644} {
		file := filepath.Join(t.TempDir(), fmt.Sprint(mode))
		os.WriteFile(file, []byte("{broken"), mode)
		if _, err := New(context.Background(), file, Backend{}); err == nil {
			t.Fatal("invalid or insecure store accepted")
		}
	}
}

func TestFreshNetworkIdentities(t *testing.T) {
	original := map[string]any{"tap": "existing", "mac": "02:00:00:00:00:01", "nics": []any{
		map[string]any{"tap": "existing0", "mac": "02:00:00:00:00:02", "switch": true},
		map[string]any{"nat": true, "mac": "02:00:00:00:00:03"},
	}}
	first, second := clone(original), clone(original)
	freshNetwork(first, nil, "a123456789abc", "02:01:01:01:01:01")
	freshNetwork(second, nil, "aabcdef123456", "02:02:02:02:02:02")
	if first["tap"] == second["tap"] || first["mac"] == second["mac"] {
		t.Fatal("legacy NIC identities shared between nodes")
	}
	for i := range first["nics"].([]any) {
		a := first["nics"].([]any)[i].(map[string]any)
		b := second["nics"].([]any)[i].(map[string]any)
		if a["mac"] == b["mac"] || a["tap"] != nil && (a["tap"] == b["tap"] || len(a["tap"].(string)) > 15) {
			t.Fatal("NIC identities reused or TAP too long")
		}
	}
	explicit := clone(original)
	freshNetwork(explicit, original, "a123456789abc", "02:01:01:01:01:01")
	if !reflect.DeepEqual(explicit, original) {
		t.Fatal("explicit network overrides were replaced")
	}
}

func TestGuestConfigPerNode(t *testing.T) {
	template := map[string]any{"base_disk": "linux.ext4", "nics": []any{map[string]any{"nat": true, "mac": "02:00:00:00:00:01"}}, "guest_config": map[string]any{
		"hostname": "node",
		"network":  map[string]any{"interfaces": []any{map[string]any{"name": "eth0", "mac": "02:00:00:00:00:01", "mode": "dhcp"}}},
	}}
	var mu sync.Mutex
	started := map[string]map[string]any{}
	backend := testBackend(func(uid string, payload map[string]any) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		started[uid] = payload
		return uid, nil
	})
	backend.Templates = func() []map[string]any {
		return []map[string]any{{"id": "linux", "source": "template", "payload": template}}
	}
	manager, err := New(context.Background(), filepath.Join(t.TempDir(), "automation.json"), backend)
	if err != nil {
		t.Fatal(err)
	}
	manager.execute = func(context.Context, Step, string, control.VMDetails, map[string]string, func(string) error) error {
		return nil
	}
	def := Definition{Name: "Pool", Steps: []Step{{Name: "pool", Template: "linux", Count: 2, User: "root", AcceptNewHostKey: true, Commands: []Command{{Script: "true"}}}}}
	saved, err := manager.Save(def)
	if err != nil {
		t.Fatal(err)
	}
	run, err := manager.Start(saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := waitRun(t, manager, run.ID); got.Status != "succeeded" {
		t.Fatalf("run status = %s (%s)", got.Status, got.Error)
	}
	hostnames := map[string]bool{}
	for uid, payload := range started {
		cfg := payload["guest_config"].(*guestconfig.Config)
		hostnames[cfg.Hostname] = true
		nicMAC := payload["nics"].([]any)[0].(map[string]any)["mac"]
		if cfg.Network.Interfaces[0].MAC != nicMAC || nicMAC == "02:00:00:00:00:01" {
			t.Fatalf("%s: guest MAC %s does not follow NIC MAC %v", uid, cfg.Network.Interfaces[0].MAC, nicMAC)
		}
	}
	if !hostnames["node-1"] || !hostnames["node-2"] {
		t.Fatalf("hostnames = %v", hostnames)
	}

	template["guest_config"] = map[string]any{"network": map[string]any{"interfaces": []any{map[string]any{"name": "eth0", "mode": "static", "addresses": []any{"10.0.0.5/24"}}}}}
	if _, err := manager.Start(saved.ID); err == nil || !strings.Contains(err.Error(), "static addresses") {
		t.Fatalf("shared static addresses error = %v", err)
	}
	def.ID = saved.ID
	def.Steps[0].Count = 1
	if saved, err = manager.Save(def); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Start(saved.ID); err == nil || !strings.Contains(err.Error(), "set the step host") {
		t.Fatalf("static NAT without host error = %v", err)
	}
}
