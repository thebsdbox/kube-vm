package egress

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, r.Method+" "+r.Host+" "+r.URL.Path+" "+string(body))
	}))
	defer srv.Close()
	dialer := &testDialer{target: srv.Listener.Addr().String()}
	f := startTestFilter(t, Config{Policy: Policy{Domains: []string{"example.com"}}, Dial: dialer.dial})
	_, httpPort, _, _ := f.Ports()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, tcpAddr(httpPort))
		},
	}}
	get := func(url string) (*http.Response, string) {
		t.Helper()
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	if _, body := get("http://api.example.com:8080/hello"); body != "GET api.example.com:8080 /hello " {
		t.Fatalf("allowed body = %q", body)
	}
	if d := dialer.dialed(); len(d) != 1 || d[0] != publicIP+":80" {
		t.Fatalf("dialed %v", d)
	}
	checkDecision(t, lastDecision(t, f), kindHTTP, "api.example.com", true, "matches example.com")

	resp, err := client.Post("http://example.com/up", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "POST example.com /up payload" {
		t.Fatalf("post body = %q", body)
	}

	resp, body2 := get("http://evil.org/steal")
	if resp.StatusCode != http.StatusForbidden || body2 != "kube-vm egress policy denied evil.org\n" ||
		resp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("denied: status=%d type=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Type"), body2)
	}
	checkDecision(t, lastDecision(t, f), kindHTTP, "evil.org", false, "not in allowlist")

	if resp, _ := get("http://private.example.com/"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("private: status=%d", resp.StatusCode)
	}
	checkDecision(t, lastDecision(t, f), kindHTTP, "private.example.com", false, "resolves only to blocked addresses")
	if len(dialer.dialed()) != 2 {
		t.Fatalf("denied requests dialed upstream: %v", dialer.dialed())
	}
}
