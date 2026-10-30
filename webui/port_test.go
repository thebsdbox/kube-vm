package webui

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGuestPortProxy(t *testing.T) {
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/nested/page?x=1", http.StatusFound)
			return
		}
		if r.URL.Path == "/external" {
			http.Redirect(w, r, "http://example.org/", http.StatusFound)
			return
		}
		if r.URL.Path == "/nested/page" {
			w.Header().Set("Set-Cookie", "guest=secret")
			w.Header().Set("Content-Security-Policy", "unsafe")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Write([]byte(r.URL.Path + "?" + r.URL.RawQuery + "|" + r.Host + "|" + r.Header.Get("Authorization") + "|" + r.Header.Get("Cookie")))
			return
		}
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<a href="/nested/page">Link</a><img src="/image"><form action="/submit"></form>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer guest.Close()
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(guest.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	available := true
	svc := Service{GuestIP: func(uid string) (string, error) {
		if uid != "test" || !available {
			return "", net.ErrClosed
		}
		return host, nil
	}}
	handler := newHandler(svc, "secret", newConsoleManager())
	request := func(method, path, token string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		r.Header.Set("Cookie", "dashboard=private")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	open := "/api/v1/vms/port?uid=test&port=" + portText
	if got := request("POST", open, "").Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthorized create: %d", got)
	}
	for _, invalid := range []string{"0", "65536", "bad"} {
		if got := request("POST", "/api/v1/vms/port?uid=test&port="+invalid, "secret").Code; got != http.StatusBadRequest {
			t.Fatalf("invalid port %s: %d", invalid, got)
		}
	}
	w := request("POST", open, "secret")
	if w.Code != http.StatusOK {
		t.Fatalf("open: %d %s", w.Code, w.Body.String())
	}
	var result struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.URL, "/vm-port/") || strings.Contains(result.URL, "secret") {
		t.Fatalf("unexpected session URL %s", result.URL)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(result.URL, "/vm-port/"), "/")
	if got := request("GET", "/vm-port/unknown/", "").Code; got != http.StatusNotFound {
		t.Fatalf("unknown session: %d", got)
	}
	w = request("GET", result.URL+"redirect", "")
	if w.Code != http.StatusFound || w.Header().Get("Location") != result.URL+"nested/page?x=1" {
		t.Fatalf("redirect: %d %s", w.Code, w.Header().Get("Location"))
	}
	if got := request("GET", result.URL+"external", "").Code; got != http.StatusBadGateway {
		t.Fatalf("external redirect: %d", got)
	}
	w = request("GET", result.URL+"nested/page?x=1", "secret")
	if w.Code != http.StatusOK || w.Body.String() != "/nested/page?x=1|"+net.JoinHostPort(host, portText)+"||" {
		t.Fatalf("proxy: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Frame-Options") != "" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unsafe proxy headers: %v", w.Header())
	}
	w = request("GET", result.URL, "")
	for _, path := range []string{"nested/page", "image", "submit"} {
		if !strings.Contains(w.Body.String(), `="`+result.URL+path+`"`) {
			t.Fatalf("root-relative path not rewritten: %s", w.Body.String())
		}
	}
	r := httptest.NewRequest("OPTIONS", result.URL+"api", nil)
	r.Header.Set("Origin", "null")
	r.Header.Set("Access-Control-Request-Method", "POST")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("sandbox preflight: %d %v", w.Code, w.Header())
	}
	available = false
	if got := request("GET", result.URL, "").Code; got != http.StatusBadGateway {
		t.Fatalf("stopped VM: %d", got)
	}
	available = true
	if got := request("DELETE", "/api/v1/vms/port?id="+id, "secret").Code; got != http.StatusOK {
		t.Fatalf("revoke: %d", got)
	}
	if got := request("GET", result.URL, "").Code; got != http.StatusNotFound {
		t.Fatalf("revoked session: %d", got)
	}
}

func TestGuestPortSessionExpires(t *testing.T) {
	ports := newPortSessions(func(string) (string, error) { return "127.0.0.1", nil })
	ports.entries["expired"] = portSession{uid: "vm", ip: "127.0.0.1", port: 80, expires: time.Now().Add(-time.Second)}
	w := httptest.NewRecorder()
	ports.ServeHTTP(w, httptest.NewRequest("GET", "/vm-port/expired/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expired session: %s", strconv.Itoa(w.Code))
	}
}

func TestGuestPortFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "let portSession =")
	end := strings.Index(frontendHTML, "function fmtUptime(")
	if start < 0 || end <= start {
		t.Fatal("port controls missing from frontend")
	}
	for _, marker := range []string{`id="port-panel"`, `id="port-frame"`, `sandbox="allow-scripts allow-forms"`, `'Web port'`} {
		if !strings.Contains(frontendHTML, marker) {
			t.Fatalf("missing port viewer markup: %s", marker)
		}
	}
	parts := strings.SplitN(frontendHTML, "<script>", 2)
	if len(parts) != 2 {
		t.Fatal("dashboard script missing")
	}
	dashboard := strings.SplitN(parts[1], "</script>", 2)[0]
	check := exec.Command(node, "--check")
	check.Stdin = strings.NewReader(strings.ReplaceAll(strings.ReplaceAll(dashboard, "__BUILDER_ENABLED__", "false"), "__SWITCH_ENABLED__", "false"))
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("dashboard JavaScript syntax: %v\n%s", err, output)
	}
	script := `
	const assert = require('node:assert/strict');
	const elements = new Map();
	const document = {getElementById(id) {
		if (!elements.has(id)) elements.set(id, {value: '', hidden: true, events: {},
			addEventListener(name, fn) { this.events[name] = fn; },
			removeAttribute(name) { if (name === 'src') this.src = ''; }});
		return elements.get(id);
	}};
	const calls = [];
	async function api(path, options) {
		calls.push({path, options});
		return {url: '/vm-port/opaque-session/'};
	}
	function revealPanel() {}
	` + frontendHTML[start:end] + `
	(async () => {
		document.getElementById('port-uid').value = 'vm-a';
		document.getElementById('port-number').value = '8080';
		await openPort();
		assert.equal(calls.at(-1).path, '/api/v1/vms/port?uid=vm-a&port=8080');
		assert.equal(document.getElementById('port-frame').src, '/vm-port/opaque-session/');
		assert.equal(document.getElementById('port-frame').hidden, false);
		await closePort();
		assert.equal(calls.at(-1).path, '/api/v1/vms/port?id=opaque-session');
		assert.equal(calls.at(-1).options.method, 'DELETE');
		assert.equal(document.getElementById('port-frame').hidden, true);
		document.getElementById('port-number').value = '65536';
		await assert.rejects(openPort(), /TCP port/);
	})().catch(err => { console.error(err); process.exit(1); });
	`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("guest port frontend: %v\n%s", err, output)
	}
}
