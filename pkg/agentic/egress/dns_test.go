package egress

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func dnsQuery(id uint16, name string) []byte {
	q := []byte{byte(id >> 8), byte(id), 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
	for l := range strings.SplitSeq(name, ".") {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	return append(q, 0, 0, 1, 0, 1) // root, QTYPE A, QCLASS IN
}

func cannedAnswer(q []byte) []byte {
	r := bytes.Clone(q)
	r[2] |= 0x80
	r[3] = 0x80
	binary.BigEndian.PutUint16(r[6:], 1)
	return append(r, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 93, 184, 216, 34)
}

// fakeUpstream serves cannedAnswer over UDP and TCP on the same port.
type fakeUpstream struct {
	addr    string
	mu      sync.Mutex
	queries [][]byte
}

func (u *fakeUpstream) got() [][]byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([][]byte(nil), u.queries...)
}

func (u *fakeUpstream) answer(q []byte) []byte {
	u.mu.Lock()
	u.queries = append(u.queries, bytes.Clone(q))
	u.mu.Unlock()
	return cannedAnswer(q)
}

func startFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	var ln net.Listener
	var pc net.PacketConn
	for range 10 {
		var err error
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		if pc, err = net.ListenPacket("udp", ln.Addr().String()); err == nil {
			break
		}
		_ = ln.Close()
	}
	if pc == nil {
		t.Fatal("could not bind matching TCP/UDP ports")
	}
	t.Cleanup(func() { _ = ln.Close(); _ = pc.Close() })
	u := &fakeUpstream{addr: ln.Addr().String()}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(u.answer(buf[:n]), addr)
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				for {
					q, err := readDNSFrame(c)
					if err != nil {
						return
					}
					_ = writeDNSFrame(c, u.answer(q))
				}
			}()
		}
	}()
	return u
}

// deadAddr returns a local address with nothing listening on it.
func deadAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func nxdomain(q []byte) []byte {
	r := bytes.Clone(q)
	r[2], r[3] = 0x81, 0x83
	return r
}

func TestDNSProxyUDP(t *testing.T) {
	up := startFakeUpstream(t)
	f := startTestFilter(t, Config{
		Policy:    Policy{Domains: []string{"example.com"}},
		Upstreams: []string{deadAddr(t), up.addr},
	})
	_, _, udpPort, _ := f.Ports()
	c, err := net.Dial("udp", tcpAddr(udpPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	exchange := func(q []byte) []byte {
		t.Helper()
		if _, err := c.Write(q); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n]
	}

	q := dnsQuery(0x1234, "API.example.com")
	if got := exchange(q); !bytes.Equal(got, cannedAnswer(q)) {
		t.Fatalf("allowed response = %x", got)
	}
	if g := up.got(); len(g) != 1 || !bytes.Equal(g[0], q) {
		t.Fatalf("upstream queries = %x", g)
	}
	checkDecision(t, lastDecision(t, f), kindDNS, "api.example.com", true, "matches example.com")

	q = dnsQuery(0xBEEF, "evil.org")
	if got := exchange(q); !bytes.Equal(got, nxdomain(q)) {
		t.Fatalf("denied response = %x, want %x", got, nxdomain(q))
	}
	checkDecision(t, lastDecision(t, f), kindDNS, "evil.org", false, "not in allowlist")

	bad := dnsQuery(0x0101, "example.com")
	bad[5] = 2 // QDCOUNT
	if got := exchange(bad); !bytes.Equal(got, []byte{1, 1, 0x81, 0x81, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("FORMERR response = %x", got)
	}
	ptr := append(dnsQuery(0x0202, "x")[:12], 0xc0, 0x0c, 0, 1, 0, 1)
	if got := exchange(ptr); len(got) != 12 || got[3]&0x0f != rcodeFormErr {
		t.Fatalf("compression pointer response = %x", got)
	}
	if len(up.got()) != 1 {
		t.Fatal("denied or malformed queries were forwarded")
	}
}

func FuzzParseDNSQuery(f *testing.F) {
	f.Add(dnsQuery(1, "www.example.com"))
	f.Fuzz(func(t *testing.T, msg []byte) {
		if q, err := parseDNSQuery(msg); err == nil {
			if r := dnsReply(msg, q.end, rcodeNXDomain); !bytes.Equal(r[12:], msg[12:q.end]) {
				t.Fatalf("question not echoed")
			}
		}
	})
}

func TestDNSProxyTCP(t *testing.T) {
	up := startFakeUpstream(t)
	f := startTestFilter(t, Config{
		Policy:    Policy{Domains: []string{"*.example.com"}},
		Upstreams: []string{deadAddr(t), up.addr},
	})
	_, _, _, tcpPort := f.Ports()
	c, err := net.Dial("tcp", tcpAddr(tcpPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))

	allowed, denied := dnsQuery(7, "www.example.com"), dnsQuery(8, "example.com")
	for _, q := range [][]byte{allowed, denied} {
		if err := writeDNSFrame(c, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range [][]byte{cannedAnswer(allowed), nxdomain(denied)} {
		got, err := readDNSFrame(c)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("response = %x, want %x", got, want)
		}
	}
	if g := up.got(); len(g) != 1 || !bytes.Equal(g[0], allowed) {
		t.Fatalf("upstream queries = %x", g)
	}
	checkDecision(t, lastDecision(t, f), kindDNS, "example.com", false, "not in allowlist")

	// A truncated frame is dropped without a response.
	_, _ = c.Write([]byte{0, 3, 1})
	_ = c.(*net.TCPConn).CloseWrite()
	if rest, _ := io.ReadAll(c); len(rest) != 0 {
		t.Fatalf("unexpected data %x", rest)
	}
}
