package webui

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const proxyTestToken = "vm-test-token"

func TestBuilderProxyAccessAndPaths(t *testing.T) {
	for _, tc := range []struct {
		name, socket, token, auth, method, path, origin, site string
		status                                                int
	}{
		{name: "disabled", token: proxyTestToken, status: 404},
		{name: "anonymous-disabled", socket: "/missing.sock", status: 404},
		{name: "whitespace-disabled", socket: "/missing.sock", token: " ", status: 404},
		{name: "auth", socket: "/missing.sock", token: proxyTestToken, status: 401},
		{name: "poll-no-bypass", socket: "/missing.sock", token: proxyTestToken, path: "/api/v1/builder/api/artifacts/disk.img?console=1", status: 401},
		{name: "origin", origin: "http://evil", status: 403},
		{name: "origin-user", origin: "http://user@vm", status: 403},
		{name: "origin-query", origin: "http://vm?x", status: 403},
		{name: "origin-fragment", origin: "http://vm#x", status: 403},
		{name: "site", site: "cross-site", status: 403},
		{name: "other-api", path: "/api/v1/builder/api/secrets", status: 404},
		{name: "slash", method: "GET", path: "/api/v1/builder/api/artifacts/a/b", status: 404},
		{name: "encoded", path: "/api/v1/builder/api/%6fperate", status: 404},
		{name: "query", path: "/api/v1/builder/api/operate?socket=/evil", status: 404},
		{name: "method", method: "DELETE", status: 404},
		{name: "unavailable", status: 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, token, auth := tc.socket, tc.token, tc.auth
			if tc.status != 401 && tc.name != "disabled" && tc.name != "anonymous-disabled" && tc.name != "whitespace-disabled" {
				socket, token, auth = "/missing.sock", proxyTestToken, "Bearer "+proxyTestToken
			}
			path, method := tc.path, tc.method
			if path == "" {
				path = "/api/v1/builder/api/operate"
			}
			if method == "" {
				method = "POST"
			}
			r := httptest.NewRequest(method, "http://vm"+path, strings.NewReader("{}"))
			r.Header.Set("Authorization", auth)
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Sec-Fetch-Site", tc.site)
			w := httptest.NewRecorder()
			newHandler(Service{BuilderSocket: socket}, token, newConsoleManager()).ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "/missing.sock") {
				t.Fatal("leaked operator path")
			}
		})
	}
}

func TestBuilderProxyStreamingAndDownload(t *testing.T) {
	dir, err := os.MkdirTemp(".", ".proxy-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket, _ := filepath.Abs(filepath.Join(dir, "s"))
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	seen := make(chan string, 2)
	backend := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Auth-Token") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" || r.Host != "builder" {
			t.Error("client credentials or host forwarded")
		}
		seen <- r.URL.RequestURI()
		if r.URL.Path == "/api/operate" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, "{\"type\":\"log\"}\n")
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, "{\"type\":\"result\"}\n")
		} else {
			w.Header().Set("Content-Disposition", `attachment; filename="disk.img"`)
			io.WriteString(w, "disk-data")
		}
	})}
	go backend.Serve(listener)
	t.Cleanup(func() { backend.Close() })
	front := httptest.NewServer(newHandler(Service{BuilderSocket: socket}, proxyTestToken, newConsoleManager()))
	t.Cleanup(front.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", front.URL+"/api/v1/builder/api/operate", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+proxyTestToken)
	req.Header.Set("X-Auth-Token", proxyTestToken)
	req.Header.Set("Proxy-Authorization", "private-proxy-token")
	req.Header.Set("Cookie", "private=value")
	req.Header.Set("Origin", front.URL)
	res, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(res.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "log") {
		t.Fatalf("not streamed: %q %v", line, err)
	}
	cancel()
	res.Body.Close()
	if path := <-seen; path != "/api/operate" {
		t.Fatal(path)
	}
	req, _ = http.NewRequest("GET", front.URL+"/api/v1/builder/api/artifacts/disk.img", nil)
	req.Header.Set("Authorization", "Bearer "+proxyTestToken)
	res, err = front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || string(body) != "disk-data" || res.Header.Get("Content-Disposition") == "" {
		t.Fatalf("bad download %d %q", res.StatusCode, body)
	}
	if path := <-seen; path != "/api/artifacts/disk.img" {
		t.Fatal(path)
	}
}
