package egress

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// clientHello captures the first TLS record written by a crypto/tls client.
func clientHello(t *testing.T, serverName string) []byte {
	t.Helper()
	c, s := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		cfg := &tls.Config{ServerName: serverName, InsecureSkipVerify: serverName == ""}
		_ = tls.Client(c, cfg).Handshake()
		_ = c.Close()
	}()
	hdr := make([]byte, 5)
	if _, err := io.ReadFull(s, hdr); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint16(hdr[3:]))
	if _, err := io.ReadFull(s, body); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	<-done
	return append(hdr, body...)
}

func TestParseClientHelloSNI(t *testing.T) {
	hello := clientHello(t, "api.example.com")
	sni, complete, err := parseClientHelloSNI(hello)
	if sni != "api.example.com" || !complete || err != nil {
		t.Fatalf("parse = %q, %v, %v", sni, complete, err)
	}

	sni, complete, err = parseClientHelloSNI(clientHello(t, ""))
	if sni != "" || !complete || err != nil {
		t.Fatalf("no SNI: parse = %q, %v, %v", sni, complete, err)
	}

	for n := range len(hello) {
		if sni, complete, err := parseClientHelloSNI(hello[:n]); complete || err != nil || sni != "" {
			t.Fatalf("truncated %d: parse = %q, %v, %v", n, sni, complete, err)
		}
	}

	// The same handshake message split across two records.
	payload := hello[5:]
	record := func(p []byte) []byte {
		return append([]byte{22, 3, 1, byte(len(p) >> 8), byte(len(p))}, p...)
	}
	split := append(record(payload[:7]), record(payload[7:])...)
	if _, complete, err := parseClientHelloSNI(split[:len(split)-1]); complete || err != nil {
		t.Errorf("split truncated: complete=%v err=%v", complete, err)
	}
	if sni, complete, err := parseClientHelloSNI(split); sni != "api.example.com" || !complete || err != nil {
		t.Errorf("split: parse = %q, %v, %v", sni, complete, err)
	}

	for _, bad := range [][]byte{
		[]byte("GET / HTTP/1.1\r\n\r\n"),
		{22, 3, 1, 0, 0},
		{22, 3, 1, 0, 4, 2, 0, 0, 0}, // ServerHello
		record([]byte{1, 0, 0, 3, 3, 3, 0}),
	} {
		if _, _, err := parseClientHelloSNI(bad); err == nil {
			t.Errorf("parse(%q) succeeded", bad)
		}
	}
}

func FuzzParseClientHelloSNI(f *testing.F) {
	f.Add([]byte{22, 3, 1, 0, 4, 1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		sni, complete, err := parseClientHelloSNI(data)
		if (err != nil || !complete) && sni != "" {
			t.Fatalf("sni %q returned with complete=%v err=%v", sni, complete, err)
		}
	})
}

func tcpAddr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func TestTLSProxy(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	dialer := &testDialer{target: up.Addr().String()}
	f := startTestFilter(t, Config{Policy: Policy{Domains: []string{"example.com"}}, Dial: dialer.dial})
	tlsPort, _, _, _ := f.Ports()

	t.Run("allowed", func(t *testing.T) {
		hello := clientHello(t, "api.example.com")
		got := make(chan []byte, 1)
		go func() {
			c, err := up.Accept()
			if err != nil {
				got <- nil
				return
			}
			defer c.Close()
			buf := make([]byte, len(hello))
			_, _ = io.ReadFull(c, buf)
			got <- buf
			_, _ = c.Write([]byte("pong"))
		}()
		c, err := net.Dial("tcp", tcpAddr(tlsPort))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		// Write in two chunks to exercise incremental reads.
		_, _ = c.Write(hello[:3])
		time.Sleep(10 * time.Millisecond)
		_, _ = c.Write(hello[3:])
		if b := <-got; !bytes.Equal(b, hello) {
			t.Fatalf("upstream received %d bytes, want exact ClientHello (%d bytes)", len(b), len(hello))
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		reply, _ := io.ReadAll(c)
		if string(reply) != "pong" {
			t.Fatalf("reply = %q", reply)
		}
		if d := dialer.dialed(); len(d) != 1 || d[0] != publicIP+":443" {
			t.Fatalf("dialed %v", d)
		}
		checkDecision(t, lastDecision(t, f), kindTLS, "api.example.com", true, "matches example.com")
	})

	denied := []struct {
		name, sni, host, reason string
	}{
		{"not allowlisted", "evil.org", "evil.org", "not in allowlist"},
		{"no SNI", "", "", "ClientHello without SNI"},
		{"private address", "private.example.com", "private.example.com", "resolves only to blocked addresses"},
	}
	for _, tt := range denied {
		t.Run(tt.name, func(t *testing.T) {
			before := len(dialer.dialed())
			c, err := net.Dial("tcp", tcpAddr(tlsPort))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, _ = c.Write(clientHello(t, tt.sni))
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if n, err := c.Read(make([]byte, 1)); n != 0 || err != io.EOF {
				t.Fatalf("read = %d, %v; want EOF", n, err)
			}
			checkDecision(t, lastDecision(t, f), kindTLS, tt.host, false, tt.reason)
			if len(dialer.dialed()) != before {
				t.Fatal("denied connection dialed upstream")
			}
		})
	}
}

func TestTLSProxyHandshake(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "secure "+r.Host)
	}))
	defer srv.Close()
	dialer := &testDialer{target: srv.Listener.Addr().String()}
	f := startTestFilter(t, Config{Policy: Policy{Domains: []string{"example.com"}}, Dial: dialer.dial})
	tlsPort, _, _, _ := f.Ports()

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, tcpAddr(tlsPort))
		},
	}}
	resp, err := client.Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "secure example.com" {
		t.Fatalf("body = %q", body)
	}
}
