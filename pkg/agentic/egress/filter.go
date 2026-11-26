package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	kindDNS  = "dns"
	kindTLS  = "tls"
	kindHTTP = "http"

	maxDecisions   = 256
	ioTimeout      = 10 * time.Second
	dialTimeout    = 10 * time.Second
	maxActiveConns = 4096
	maxUDPInFlight = 64
)

var (
	errClosed       = errors.New("egress filter closed")
	errResolve      = errors.New("cannot resolve host")
	errBlockedAddrs = errors.New("resolves only to blocked addresses")
)

// Decision records one policy decision.
type Decision struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"` // "dns", "tls", "http"
	Host    string    `json:"host"` // may be "" (e.g. ClientHello without SNI)
	Allowed bool      `json:"allowed"`
	Reason  string    `json:"reason,omitempty"`
}

// Stats counts decisions since Start.
type Stats struct {
	Allowed uint64 `json:"allowed"`
	Denied  uint64 `json:"denied"`
}

// Runner executes a firewall command such as ("iptables", "-t", "nat", "-I", ...).
// The returned error includes the command's combined output.
type Runner func(name string, args ...string) error

// Config configures a Filter.
type Config struct {
	Tap        string // host TAP interface name (required)
	Gateway    string // host-side IPv4 gateway address on the TAP (required); proxies listen here
	GuestIP    string // guest IPv4, used as -s match in firewall rules when set
	Policy     Policy
	Upstreams  []string       // DNS upstreams "ip:port"; default: /etc/resolv.conf nameservers, else 1.1.1.1:53
	OnDecision func(Decision) // optional; called synchronously, possibly concurrently, for every decision (keep it cheap)
	Runner     Runner         // optional; default runs the command via os/exec
	// Dial is used for upstream TCP connections after policy and address
	// checks; default net.Dialer with a 10s timeout.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Resolve resolves upstream hostnames for TLS/HTTP; default
	// net.DefaultResolver.LookupIPAddr.
	Resolve func(ctx context.Context, host string) ([]net.IP, error)
	// ListenHost overrides the listen address (default Gateway).
	ListenHost   string
	SkipFirewall bool
}

type listenPorts struct{ tls, http, dnsUDP, dnsTCP int }

// Filter is a running per-VM egress filter.
type Filter struct {
	log        *slog.Logger
	upstreams  []string
	dial       func(ctx context.Context, network, address string) (net.Conn, error)
	resolve    func(ctx context.Context, host string) ([]net.IP, error)
	onDecision func(Decision)

	ctx    context.Context
	cancel context.CancelFunc

	tlsLn, httpLn, dnsTCPLn net.Listener
	dnsUDP                  net.PacketConn
	ports                   listenPorts
	udpSem                  chan struct{}
	wg                      sync.WaitGroup

	fwMu   sync.Mutex // serializes firewall transitions
	fw     *firewall  // nil when SkipFirewall
	closed atomic.Bool

	polMu  sync.RWMutex
	policy Policy

	decMu     sync.Mutex
	decisions [maxDecisions]Decision
	decNext   int
	decCount  int
	allowed   atomic.Uint64
	denied    atomic.Uint64

	connMu sync.Mutex
	conns  map[net.Conn]struct{} // nil once closed

	closeOnce sync.Once
	closeErr  error
}

// Start binds the TLS, HTTP and DNS (UDP and TCP) proxies on ephemeral ports
// and, unless SkipFirewall is set or the policy is open, installs the firewall
// rules redirecting guest traffic to them. The filter stops when ctx is
// cancelled or Close is called.
func Start(ctx context.Context, cfg Config) (*Filter, error) {
	if cfg.Tap == "" {
		return nil, errors.New("egress: tap interface required")
	}
	if ip := net.ParseIP(cfg.Gateway); ip == nil || ip.To4() == nil {
		return nil, fmt.Errorf("egress: invalid gateway %q", cfg.Gateway)
	}
	if cfg.GuestIP != "" {
		if ip := net.ParseIP(cfg.GuestIP); ip == nil || ip.To4() == nil {
			return nil, fmt.Errorf("egress: invalid guest IP %q", cfg.GuestIP)
		}
	}
	pol, err := NormalizePolicy(cfg.Policy)
	if err != nil {
		return nil, err
	}
	if !cfg.SkipFirewall {
		if err := firewallSupported(); err != nil {
			return nil, err
		}
	}

	f := &Filter{
		log:        slog.With("component", "egress", "tap", cfg.Tap),
		upstreams:  normalizeUpstreams(cfg.Upstreams),
		dial:       cfg.Dial,
		resolve:    cfg.Resolve,
		onDecision: cfg.OnDecision,
		policy:     pol,
		udpSem:     make(chan struct{}, maxUDPInFlight),
		conns:      make(map[net.Conn]struct{}),
	}
	if f.dial == nil {
		f.dial = (&net.Dialer{Timeout: dialTimeout}).DialContext
	}
	if f.resolve == nil {
		f.resolve = lookupIP
	}

	host := cfg.ListenHost
	if host == "" {
		host = cfg.Gateway
	}
	if err := f.listen(ctx, host); err != nil {
		f.closeListeners()
		return nil, err
	}

	if !cfg.SkipFirewall {
		runner := cfg.Runner
		if runner == nil {
			runner = execRunner
		}
		f.fw = newFirewall(cfg, f.ports, runner, f.log)
		if pol.Mode == ModeAllowlist {
			if err := f.fw.install(); err != nil {
				f.closeListeners()
				return nil, err
			}
		}
	}

	f.ctx, f.cancel = context.WithCancel(ctx)
	f.wg.Add(4)
	go f.serve(f.tlsLn, kindTLS, f.handleTLS)
	go f.serve(f.httpLn, kindHTTP, f.handleHTTP)
	go f.serve(f.dnsTCPLn, kindDNS, f.handleDNSTCP)
	go f.serveDNSUDP()
	// Registered on f.ctx so the callback is released once Close cancels it.
	context.AfterFunc(f.ctx, func() { _ = f.Close() })

	f.log.Info("egress filter started", "mode", pol.Mode, "domains", len(pol.Domains),
		"tls_port", f.ports.tls, "http_port", f.ports.http, "dns_udp_port", f.ports.dnsUDP, "dns_tcp_port", f.ports.dnsTCP)
	return f, nil
}

func (f *Filter) listen(ctx context.Context, host string) error {
	var lc net.ListenConfig
	addr := net.JoinHostPort(host, "0")
	for _, ln := range []*net.Listener{&f.tlsLn, &f.httpLn, &f.dnsTCPLn} {
		l, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("egress listen tcp %s: %w", addr, err)
		}
		*ln = l
	}
	pc, err := lc.ListenPacket(ctx, "udp", addr)
	if err != nil {
		return fmt.Errorf("egress listen udp %s: %w", addr, err)
	}
	f.dnsUDP = pc
	f.ports = listenPorts{
		tls:    f.tlsLn.Addr().(*net.TCPAddr).Port,
		http:   f.httpLn.Addr().(*net.TCPAddr).Port,
		dnsUDP: pc.LocalAddr().(*net.UDPAddr).Port,
		dnsTCP: f.dnsTCPLn.Addr().(*net.TCPAddr).Port,
	}
	return nil
}

func (f *Filter) closeListeners() {
	for _, ln := range []net.Listener{f.tlsLn, f.httpLn, f.dnsTCPLn} {
		if ln != nil {
			_ = ln.Close()
		}
	}
	if f.dnsUDP != nil {
		_ = f.dnsUDP.Close()
	}
}

// Policy returns a copy of the current policy.
func (f *Filter) Policy() Policy {
	p := f.currentPolicy()
	p.Domains = slices.Clone(p.Domains)
	return p
}

// currentPolicy returns the policy without copying Domains; policies are
// replaced wholesale and never mutated.
func (f *Filter) currentPolicy() Policy {
	f.polMu.RLock()
	defer f.polMu.RUnlock()
	return f.policy
}

func (f *Filter) swapPolicy(p Policy) Policy {
	f.polMu.Lock()
	defer f.polMu.Unlock()
	old := f.policy
	f.policy = p
	return old
}

// SetPolicy normalizes and applies p. Switching to open removes the firewall
// rules; switching to allowlist (re)installs them. If removal fails the new
// policy still applies and the error is returned.
func (f *Filter) SetPolicy(p Policy) error {
	np, err := NormalizePolicy(p)
	if err != nil {
		return err
	}
	f.fwMu.Lock()
	defer f.fwMu.Unlock()
	if f.closed.Load() {
		return errClosed
	}
	old := f.swapPolicy(np)
	f.log.Info("egress policy updated", "mode", np.Mode, "domains", len(np.Domains), "allow_private", np.AllowPrivate)
	if f.fw == nil {
		return nil
	}
	if np.Mode == ModeOpen {
		return f.fw.remove()
	}
	if err := f.fw.install(); err != nil {
		f.swapPolicy(old)
		return err
	}
	return nil
}

// Decisions returns the most recent decisions, oldest first.
func (f *Filter) Decisions() []Decision {
	f.decMu.Lock()
	defer f.decMu.Unlock()
	out := make([]Decision, 0, f.decCount)
	start := (f.decNext - f.decCount + maxDecisions) % maxDecisions
	for i := range f.decCount {
		out = append(out, f.decisions[(start+i)%maxDecisions])
	}
	return out
}

func (f *Filter) Stats() Stats {
	return Stats{Allowed: f.allowed.Load(), Denied: f.denied.Load()}
}

func (f *Filter) Ports() (tls, http, dnsUDP, dnsTCP int) {
	return f.ports.tls, f.ports.http, f.ports.dnsUDP, f.ports.dnsTCP
}

// Active reports whether the firewall rules are installed. With SkipFirewall
// it reports whether they would be, i.e. whether the policy is an allowlist.
func (f *Filter) Active() bool {
	if f.fw != nil {
		return f.fw.active()
	}
	return !f.closed.Load() && f.currentPolicy().Mode == ModeAllowlist
}

// Close removes the firewall rules, closes the listeners and all proxied
// connections, and waits for the accept loops to exit. It is idempotent.
func (f *Filter) Close() error {
	f.closeOnce.Do(func() {
		f.fwMu.Lock()
		f.closed.Store(true)
		if f.fw != nil {
			f.closeErr = f.fw.remove()
		}
		f.fwMu.Unlock()

		f.cancel()
		f.closeListeners()
		f.connMu.Lock()
		for c := range f.conns {
			_ = c.Close()
		}
		f.conns = nil
		f.connMu.Unlock()
		f.wg.Wait()
		f.log.Info("egress filter stopped")
	})
	return f.closeErr
}

func (f *Filter) record(kind, host string, allowed bool, reason string) {
	d := Decision{Time: time.Now(), Kind: kind, Host: host, Allowed: allowed, Reason: reason}
	f.decMu.Lock()
	f.decisions[f.decNext] = d
	f.decNext = (f.decNext + 1) % maxDecisions
	f.decCount = min(f.decCount+1, maxDecisions)
	f.decMu.Unlock()
	if allowed {
		f.allowed.Add(1)
		f.log.Debug("egress allowed", "kind", kind, "host", host, "reason", reason)
	} else {
		f.denied.Add(1)
		f.log.Info("egress denied", "kind", kind, "host", host, "reason", reason)
	}
	if f.onDecision != nil {
		f.onDecision(d)
	}
}

func (f *Filter) track(c net.Conn) bool {
	f.connMu.Lock()
	defer f.connMu.Unlock()
	if f.conns == nil || len(f.conns) >= maxActiveConns {
		return false
	}
	f.conns[c] = struct{}{}
	return true
}

func (f *Filter) untrack(c net.Conn) {
	f.connMu.Lock()
	delete(f.conns, c)
	f.connMu.Unlock()
	_ = c.Close()
}

func (f *Filter) recoverPanic(kind string) {
	if r := recover(); r != nil {
		f.log.Error("egress handler panic", "kind", kind, "panic", r)
	}
}

// acceptBackoff pauses after a non-fatal accept/read error; it reports false
// when the filter is shutting down.
func (f *Filter) acceptBackoff(kind string, err error) bool {
	if f.closed.Load() || errors.Is(err, net.ErrClosed) {
		return false
	}
	f.log.Warn("egress listener error", "listener", kind, "error", err)
	select {
	case <-f.ctx.Done():
		return false
	case <-time.After(50 * time.Millisecond):
		return true
	}
}

func (f *Filter) serve(ln net.Listener, kind string, handle func(net.Conn)) {
	defer f.wg.Done()
	for {
		c, err := ln.Accept()
		if err != nil {
			if !f.acceptBackoff(kind, err) {
				return
			}
			continue
		}
		if !f.track(c) {
			f.log.Debug("egress connection rejected", "listener", kind, "remote", c.RemoteAddr().String())
			_ = c.Close()
			continue
		}
		go func() {
			defer f.untrack(c)
			defer f.recoverPanic(kind)
			handle(c)
		}()
	}
}

// connect applies the policy and upstream address checks for host, records
// the decision and dials host:port. It returns a nil conn when denied
// (allowed=false) or when the dial failed (allowed=true).
func (f *Filter) connect(kind, host, port string) (up net.Conn, allowed bool) {
	pol := f.currentPolicy()
	ok, reason := pol.Allows(host)
	if !ok {
		f.record(kind, host, false, reason)
		return nil, false
	}
	ctx, cancel := context.WithTimeout(f.ctx, dialTimeout)
	defer cancel()
	ip, err := f.pickIP(ctx, host, pol.AllowPrivate)
	if err != nil {
		f.record(kind, host, false, err.Error())
		return nil, false
	}
	f.record(kind, host, true, reason)
	addr := net.JoinHostPort(ip.String(), port)
	up, err = f.dial(ctx, "tcp", addr)
	if err != nil {
		f.log.Warn("egress upstream dial failed", "kind", kind, "host", host, "addr", addr, "error", err)
		return nil, true
	}
	if !f.track(up) {
		_ = up.Close()
		return nil, true
	}
	return up, true
}

// pickIP returns the first safe resolved address, preferring IPv4.
func (f *Filter) pickIP(ctx context.Context, host string, allowPrivate bool) (net.IP, error) {
	ips, err := f.resolve(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, errResolve
	}
	var v6 net.IP
	for _, ip := range ips {
		if !safeIP(ip, allowPrivate) {
			continue
		}
		if ip.To4() != nil {
			return ip, nil
		}
		if v6 == nil {
			v6 = ip
		}
	}
	if v6 == nil {
		return nil, errBlockedAddrs
	}
	return v6, nil
}

// splice copies data in both directions until both sides are done.
func splice(client, upstream net.Conn) {
	done := make(chan struct{})
	go func() {
		pipe(upstream, client)
		close(done)
	}()
	pipe(client, upstream)
	<-done
}

func pipe(dst, src net.Conn) {
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = src.Close()
		return
	}
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = dst.Close()
	}
}

func lookupIP(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, len(addrs))
	for i, a := range addrs {
		ips[i] = a.IP
	}
	return ips, nil
}

func normalizeUpstreams(in []string) []string {
	var out []string
	for _, u := range in {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(u); err != nil {
			u = net.JoinHostPort(strings.Trim(u, "[]"), "53")
		}
		out = append(out, u)
	}
	if len(out) == 0 {
		out = resolvConfUpstreams("/etc/resolv.conf")
	}
	if len(out) == 0 {
		out = []string{"1.1.1.1:53"}
	}
	return out
}

func resolvConfUpstreams(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		if a, err := netip.ParseAddr(fields[1]); err == nil {
			out = append(out, netip.AddrPortFrom(a, 53).String())
		}
	}
	return out
}

func execRunner(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}
