package egress

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

const publicIP = "93.184.216.34"

// testDialer redirects every upstream dial to target and records the
// requested addresses.
type testDialer struct {
	target string
	mu     sync.Mutex
	addrs  []string
}

func (d *testDialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, address)
	d.mu.Unlock()
	var nd net.Dialer
	return nd.DialContext(ctx, network, d.target)
}

func (d *testDialer) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

// testResolve maps *.example.com to a public address, private.example.com to
// a private one and everything else to NXDOMAIN.
func testResolve(_ context.Context, host string) ([]net.IP, error) {
	switch host {
	case "private.example.com":
		return []net.IP{net.ParseIP("10.0.0.5"), net.ParseIP("10.249.0.2")}, nil
	case "example.com", "api.example.com":
		return []net.IP{net.ParseIP("2606:2800::1"), net.ParseIP(publicIP)}, nil
	}
	return nil, errors.New("no such host")
}

func startTestFilter(t *testing.T, cfg Config) *Filter {
	t.Helper()
	cfg.Tap = "kvm-tap-test"
	cfg.Gateway = "10.249.3.1"
	cfg.ListenHost = "127.0.0.1"
	if cfg.Runner == nil {
		cfg.SkipFirewall = true
	}
	if cfg.Resolve == nil {
		cfg.Resolve = testResolve
	}
	if cfg.Upstreams == nil {
		cfg.Upstreams = []string{"127.0.0.1:1"}
	}
	f, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return f
}

func lastDecision(t *testing.T, f *Filter) Decision {
	t.Helper()
	ds := f.Decisions()
	if len(ds) == 0 {
		t.Fatal("no decisions recorded")
	}
	return ds[len(ds)-1]
}

func checkDecision(t *testing.T, got Decision, kind, host string, allowed bool, reason string) {
	t.Helper()
	if got.Kind != kind || got.Host != host || got.Allowed != allowed || got.Reason != reason || got.Time.IsZero() {
		t.Errorf("decision = %+v, want kind=%s host=%q allowed=%v reason=%q", got, kind, host, allowed, reason)
	}
}

func TestSetPolicyTogglesActive(t *testing.T) {
	var seen []Decision
	f := startTestFilter(t, Config{Policy: Policy{Mode: ModeOpen}, OnDecision: func(d Decision) { seen = append(seen, d) }})
	if f.Active() {
		t.Fatal("open policy should not be active")
	}
	if err := f.SetPolicy(Policy{Domains: []string{"GitHub.com"}}); err != nil {
		t.Fatal(err)
	}
	if !f.Active() {
		t.Fatal("allowlist policy should be active")
	}
	if p := f.Policy(); p.Mode != ModeAllowlist || len(p.Domains) != 1 || p.Domains[0] != "github.com" {
		t.Fatalf("policy = %+v", p)
	}
	if err := f.SetPolicy(Policy{Mode: "bogus"}); err == nil || !f.Active() {
		t.Fatalf("invalid policy: err=%v active=%v", err, f.Active())
	}
	if err := f.SetPolicy(Policy{Mode: ModeOpen}); err != nil || f.Active() {
		t.Fatalf("back to open: err=%v active=%v", err, f.Active())
	}

	f.record(kindDNS, "a.example.com", true, "x")
	f.record(kindDNS, "b.example.com", false, "y")
	if s := f.Stats(); s.Allowed != 1 || s.Denied != 1 || len(seen) != 2 {
		t.Fatalf("stats = %+v, callbacks = %d", s, len(seen))
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if f.Active() || f.SetPolicy(Policy{}) == nil {
		t.Fatal("closed filter should be inactive and reject SetPolicy")
	}
}

func TestDecisionRing(t *testing.T) {
	f := startTestFilter(t, Config{})
	for i := range maxDecisions + 10 {
		f.record(kindDNS, string(rune('a'+i%26))+".example.com", i%2 == 0, "")
	}
	ds := f.Decisions()
	if len(ds) != maxDecisions {
		t.Fatalf("len = %d", len(ds))
	}
	if ds[0].Host != string(rune('a'+10%26))+".example.com" {
		t.Errorf("oldest = %q", ds[0].Host)
	}
	if s := f.Stats(); s.Allowed+s.Denied != maxDecisions+10 {
		t.Errorf("stats = %+v", s)
	}
}

func TestContextCancelCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f, err := Start(ctx, Config{Tap: "kvm-tap-test", Gateway: "10.249.3.1", ListenHost: "127.0.0.1", SkipFirewall: true})
	if err != nil {
		t.Fatal(err)
	}
	tlsPort, _, _, _ := f.Ports()
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(tlsPort)))
		if err != nil {
			break
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatal("listener still open after context cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStartValidation(t *testing.T) {
	for _, cfg := range []Config{
		{Gateway: "10.249.3.1", SkipFirewall: true},
		{Tap: "t", Gateway: "fe80::1", SkipFirewall: true},
		{Tap: "t", Gateway: "10.249.3.1", GuestIP: "nope", SkipFirewall: true},
		{Tap: "t", Gateway: "10.249.3.1", SkipFirewall: true, Policy: Policy{Domains: []string{"*"}}},
	} {
		if f, err := Start(context.Background(), cfg); err == nil {
			_ = f.Close()
			t.Errorf("Start(%+v) succeeded", cfg)
		}
	}
}
