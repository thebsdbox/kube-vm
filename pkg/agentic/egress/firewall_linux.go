//go:build linux

package egress

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
)

// rule is a firewall rule without its operation (-I/-D).
type rule struct {
	bin      string // iptables or ip6tables
	table    string // "" for filter
	chain    string
	spec     []string
	optional bool // best effort; failure to install is ignored
}

func (r rule) args(op string) []string {
	a := []string{"-w"}
	if r.table != "" {
		a = append(a, "-t", r.table)
	}
	a = append(a, op, r.chain)
	if op == "-I" {
		a = append(a, "1")
	}
	return append(a, r.spec...)
}

func (r rule) String() string {
	return r.bin + " " + strings.Join(r.args("-I"), " ")
}

// rules returns the egress rules in their desired final order within each
// chain. Every rule is inserted at position 1, so install walks the list
// backwards.
func rules(cfg Config, p listenPorts) []rule {
	tap, gw := cfg.Tap, cfg.Gateway
	var src []string
	if cfg.GuestIP != "" {
		src = []string{"-s", cfg.GuestIP}
	}
	spec := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	dnat := func(proto string, dport, to int) rule {
		return rule{bin: "iptables", table: "nat", chain: "PREROUTING", spec: spec(
			[]string{"-i", tap}, src,
			[]string{"-p", proto, "--dport", strconv.Itoa(dport), "-j", "DNAT", "--to-destination", net.JoinHostPort(gw, strconv.Itoa(to))})}
	}
	accept := func(proto string, port int) rule {
		return rule{bin: "iptables", chain: "INPUT", spec: spec(
			[]string{"-i", tap}, src,
			[]string{"-d", gw, "-p", proto, "--dport", strconv.Itoa(port), "-j", "ACCEPT"})}
	}
	rs := []rule{
		dnat("tcp", 443, p.tls),
		dnat("tcp", 80, p.http),
		dnat("udp", 53, p.dnsUDP),
		dnat("tcp", 53, p.dnsTCP),
		{bin: "iptables", chain: "FORWARD", spec: []string{"-i", tap, "-j", "DROP"}},
		{bin: "iptables", chain: "INPUT", spec: []string{"-i", tap, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"}},
		{bin: "iptables", chain: "INPUT", spec: []string{"-i", tap, "-p", "udp", "--sport", "68", "--dport", "67", "-j", "ACCEPT"}},
		accept("tcp", p.tls),
		accept("tcp", p.http),
		accept("udp", p.dnsUDP),
		accept("tcp", p.dnsTCP),
		{bin: "iptables", chain: "INPUT", spec: []string{"-i", tap, "-j", "DROP"}},
		{bin: "ip6tables", chain: "FORWARD", spec: []string{"-i", tap, "-j", "DROP"}, optional: true},
		{bin: "ip6tables", chain: "INPUT", spec: []string{"-i", tap, "-j", "DROP"}, optional: true},
	}
	for i := range rs {
		rs[i].spec = append(rs[i].spec, "-m", "comment", "--comment", "kube-vm:egress:"+tap)
	}
	return rs
}

type firewall struct {
	mu        sync.Mutex
	run       Runner
	log       *slog.Logger
	rules     []rule
	installed []rule // in installation order
}

func firewallSupported() error { return nil }

func newFirewall(cfg Config, p listenPorts, run Runner, log *slog.Logger) *firewall {
	return &firewall{run: run, log: log, rules: rules(cfg, p)}
}

func (fw *firewall) active() bool {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return len(fw.installed) > 0
}

// install inserts all rules, rolling back on failure of a required rule.
func (fw *firewall) install() error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if len(fw.installed) > 0 {
		return nil
	}
	// Walking backwards installs the DROP rules before the DNAT/ACCEPT rules,
	// so a partially installed rule set fails closed.
	var done []rule
	for i := len(fw.rules) - 1; i >= 0; i-- {
		r := fw.rules[i]
		if err := fw.run(r.bin, r.args("-I")...); err != nil {
			if r.optional {
				fw.log.Debug("egress optional firewall rule skipped", "rule", r.String(), "error", err)
				continue
			}
			if rbErr := fw.delete(done); rbErr != nil {
				fw.log.Warn("egress firewall rollback incomplete", "error", rbErr)
			}
			return fmt.Errorf("egress firewall install %q: %w", r.String(), err)
		}
		done = append(done, r)
	}
	fw.installed = done
	fw.log.Debug("egress firewall installed", "rules", len(done))
	return nil
}

// remove deletes all installed rules, continuing past errors.
func (fw *firewall) remove() error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	err := fw.delete(fw.installed)
	fw.installed = nil
	return err
}

// delete removes rules in reverse installation order.
func (fw *firewall) delete(rs []rule) error {
	var errs []error
	for i := len(rs) - 1; i >= 0; i-- {
		r := rs[i]
		if err := fw.run(r.bin, r.args("-D")...); err != nil {
			errs = append(errs, fmt.Errorf("egress firewall remove %q: %w", r.String(), err))
		}
	}
	return errors.Join(errs...)
}
