//go:build linux

package egress

import (
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeTables models iptables chains for -I <chain> 1 and -D commands.
type fakeTables struct {
	mu     sync.Mutex
	cmds   []string
	chains map[string][]string
	fail   func(n int, name string, args []string) bool
}

func newFakeTables() *fakeTables { return &fakeTables{chains: map[string][]string{}} }

func (ft *fakeTables) run(name string, args ...string) error {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.cmds = append(ft.cmds, name+" "+strings.Join(args, " "))
	if ft.fail != nil && ft.fail(len(ft.cmds), name, args) {
		return errors.New("simulated failure")
	}
	a := args
	if a[0] != "-w" {
		return errors.New("missing -w")
	}
	a, table := a[1:], "filter"
	if a[0] == "-t" {
		table, a = a[1], a[2:]
	}
	op, key := a[0], name+" "+table+" "+a[1]
	a = a[2:]
	switch op {
	case "-I":
		if a[0] != "1" {
			return errors.New("insert without position 1")
		}
		ft.chains[key] = slices.Insert(ft.chains[key], 0, strings.Join(a[1:], " "))
	case "-D":
		spec := strings.Join(a, " ")
		i := slices.Index(ft.chains[key], spec)
		if i < 0 {
			return errors.New("no such rule")
		}
		ft.chains[key] = slices.Delete(ft.chains[key], i, i+1)
	default:
		return errors.New("unexpected op " + op)
	}
	return nil
}

func (ft *fakeTables) snapshot() (map[string][]string, int) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	out := map[string][]string{}
	for k, v := range ft.chains {
		if len(v) > 0 {
			out[k] = slices.Clone(v)
		}
	}
	return out, len(ft.cmds)
}

var testPorts = listenPorts{tls: 1001, http: 1002, dnsUDP: 1003, dnsTCP: 1004}

func testFirewallConfig() Config {
	return Config{Tap: "kvm-tap3", Gateway: "10.249.3.1", GuestIP: "10.249.3.2"}
}

func expectedChains() map[string][]string {
	chains := map[string][]string{
		"iptables nat PREROUTING": {
			"-i kvm-tap3 -s 10.249.3.2 -p tcp --dport 443 -j DNAT --to-destination 10.249.3.1:1001",
			"-i kvm-tap3 -s 10.249.3.2 -p tcp --dport 80 -j DNAT --to-destination 10.249.3.1:1002",
			"-i kvm-tap3 -s 10.249.3.2 -p udp --dport 53 -j DNAT --to-destination 10.249.3.1:1003",
			"-i kvm-tap3 -s 10.249.3.2 -p tcp --dport 53 -j DNAT --to-destination 10.249.3.1:1004",
		},
		"iptables filter FORWARD": {"-i kvm-tap3 -j DROP"},
		"iptables filter INPUT": {
			"-i kvm-tap3 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT",
			"-i kvm-tap3 -p udp --sport 68 --dport 67 -j ACCEPT",
			"-i kvm-tap3 -s 10.249.3.2 -d 10.249.3.1 -p tcp --dport 1001 -j ACCEPT",
			"-i kvm-tap3 -s 10.249.3.2 -d 10.249.3.1 -p tcp --dport 1002 -j ACCEPT",
			"-i kvm-tap3 -s 10.249.3.2 -d 10.249.3.1 -p udp --dport 1003 -j ACCEPT",
			"-i kvm-tap3 -s 10.249.3.2 -d 10.249.3.1 -p tcp --dport 1004 -j ACCEPT",
			"-i kvm-tap3 -j DROP",
		},
		"ip6tables filter FORWARD": {"-i kvm-tap3 -j DROP"},
		"ip6tables filter INPUT":   {"-i kvm-tap3 -j DROP"},
	}
	for _, specs := range chains {
		for i := range specs {
			specs[i] += " -m comment --comment kube-vm:egress:kvm-tap3"
		}
	}
	return chains
}

func equalChains(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func TestFirewallInstallRemove(t *testing.T) {
	ft := newFakeTables()
	fw := newFirewall(testFirewallConfig(), testPorts, ft.run, slog.Default())
	if err := fw.install(); err != nil {
		t.Fatal(err)
	}
	chains, n := ft.snapshot()
	if !equalChains(chains, expectedChains()) {
		t.Fatalf("chains = %q", chains)
	}
	if n != len(rules(testFirewallConfig(), testPorts)) || !fw.active() {
		t.Fatalf("commands = %d, active = %v", n, fw.active())
	}
	if err := fw.install(); err != nil {
		t.Fatal(err)
	}
	if _, n2 := ft.snapshot(); n2 != n {
		t.Fatal("second install ran commands")
	}
	if err := fw.remove(); err != nil {
		t.Fatal(err)
	}
	if chains, _ := ft.snapshot(); len(chains) != 0 || fw.active() {
		t.Fatalf("after remove chains = %q active = %v", chains, fw.active())
	}
	if err := fw.remove(); err != nil {
		t.Fatal(err)
	}
}

func TestFirewallRollback(t *testing.T) {
	required := 0
	for _, r := range rules(testFirewallConfig(), testPorts) {
		if !r.optional {
			required++
		}
	}
	for failAt := 1; failAt <= required; failAt++ {
		ft := newFakeTables()
		inserts := 0
		ft.fail = func(_ int, name string, args []string) bool {
			if name != "iptables" || !slices.Contains(args, "-I") {
				return false
			}
			inserts++
			return inserts == failAt
		}
		fw := newFirewall(testFirewallConfig(), testPorts, ft.run, slog.Default())
		if err := fw.install(); err == nil {
			t.Fatalf("failAt %d: install succeeded", failAt)
		}
		if chains, _ := ft.snapshot(); len(chains) != 0 || fw.active() {
			t.Fatalf("failAt %d: leftover chains %q", failAt, chains)
		}
	}
}

func TestFirewallIPv6Optional(t *testing.T) {
	ft := newFakeTables()
	ft.fail = func(_ int, name string, _ []string) bool { return name == "ip6tables" }
	fw := newFirewall(testFirewallConfig(), testPorts, ft.run, slog.Default())
	if err := fw.install(); err != nil {
		t.Fatal(err)
	}
	want := expectedChains()
	delete(want, "ip6tables filter FORWARD")
	delete(want, "ip6tables filter INPUT")
	if chains, _ := ft.snapshot(); !equalChains(chains, want) {
		t.Fatalf("chains = %q", chains)
	}
	_, before := ft.snapshot()
	if err := fw.remove(); err != nil {
		t.Fatal(err)
	}
	for _, c := range ft.cmds[before:] {
		if strings.HasPrefix(c, "ip6tables") {
			t.Fatalf("removal ran %q for a rule that was never installed", c)
		}
	}
}

func TestFirewallRemoveContinuesPastErrors(t *testing.T) {
	ft := newFakeTables()
	fw := newFirewall(testFirewallConfig(), testPorts, ft.run, slog.Default())
	if err := fw.install(); err != nil {
		t.Fatal(err)
	}
	ft.fail = func(_ int, _ string, args []string) bool {
		return slices.Contains(args, "-D") && slices.Contains(args, "FORWARD")
	}
	if err := fw.remove(); err == nil {
		t.Fatal("remove error not reported")
	}
	chains, _ := ft.snapshot()
	if len(chains) != 2 || chains["iptables filter FORWARD"] == nil || chains["ip6tables filter FORWARD"] == nil || fw.active() {
		t.Fatalf("chains = %q active = %v", chains, fw.active())
	}
}

func TestFilterFirewallLifecycle(t *testing.T) {
	ft := newFakeTables()
	f := startTestFilter(t, Config{Policy: Policy{Mode: ModeOpen}, Runner: ft.run})
	if chains, n := ft.snapshot(); n != 0 || len(chains) != 0 || f.Active() {
		t.Fatal("open policy installed rules")
	}
	if err := f.SetPolicy(Policy{Domains: []string{"github.com"}}); err != nil {
		t.Fatal(err)
	}
	chains, _ := ft.snapshot()
	tlsPort, _, _, _ := f.Ports()
	if !f.Active() || !slices.Contains(chains["iptables nat PREROUTING"],
		"-i kvm-tap-test -p tcp --dport 443 -j DNAT --to-destination 10.249.3.1:"+strconv.Itoa(tlsPort)+" -m comment --comment kube-vm:egress:kvm-tap-test") {
		t.Fatalf("active = %v chains = %q", f.Active(), chains)
	}
	if err := f.SetPolicy(Policy{Mode: ModeOpen}); err != nil || f.Active() {
		t.Fatalf("open: err = %v active = %v", err, f.Active())
	}
	if err := f.SetPolicy(Policy{Domains: []string{"github.com"}}); err != nil || !f.Active() {
		t.Fatalf("allowlist again: err = %v active = %v", err, f.Active())
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if chains, _ := ft.snapshot(); len(chains) != 0 || f.Active() {
		t.Fatalf("after Close chains = %q", chains)
	}

	ft = newFakeTables()
	ft.fail = func(n int, _ string, _ []string) bool { return n == 3 }
	if _, err := Start(t.Context(), Config{Tap: "t", Gateway: "10.249.3.1", ListenHost: "127.0.0.1", Runner: ft.run}); err == nil {
		t.Fatal("Start succeeded despite firewall failure")
	}
	if chains, _ := ft.snapshot(); len(chains) != 0 {
		t.Fatalf("failed Start left rules %q", chains)
	}
}
