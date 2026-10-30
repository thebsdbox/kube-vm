package webui

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const proxyTestToken = "vm-test-token"

func TestBuilderUIRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, socket, token string
		enabled             bool
	}{
		{"enabled", "/operator/private.sock", proxyTestToken, true},
		{"no socket", "", proxyTestToken, false},
		{"no token", "/operator/private.sock", "", false},
		{"blank token", "/operator/private.sock", " ", false},
		{"relative socket", "private.sock", proxyTestToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(Service{BuilderSocket: tc.socket}, tc.token, newConsoleManager())
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/builder", nil))
			if tc.enabled {
				if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/builder/" {
					t.Fatal("missing canonical builder redirect")
				}
			} else if w.Code != http.StatusNotFound {
				t.Fatal("disabled builder route redirected")
			}
			for _, path := range []string{"/builder/", "/builder/app.js", "/builder/style.css", "/builder/dockerfiles.json"} {
				w = httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
				want := http.StatusNotFound
				if tc.enabled {
					want = http.StatusOK
				}
				if w.Code != want {
					t.Fatalf("%s: status %d want %d", path, w.Code, want)
				}
				body := w.Body.String()
				if strings.Contains(body, proxyTestToken) || strings.Contains(body, "operator/private.sock") {
					t.Fatal("operator credentials/configuration leaked")
				}
				if tc.enabled {
					if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") {
						t.Fatal("missing asset security headers")
					}
					if path == "/builder/" && (!strings.Contains(body, `data-integrated="true"`) || !strings.Contains(body, `href="./style.css"`)) {
						t.Fatal("page not configured for integrated assets")
					}
					if path == "/builder/app.js" {
						for _, text := range []string{`integrated?"/api/v1/builder/api/":"/api/"`, `stored("kubevm_web_token").trim()`, `"Authorization":"Bearer "+token`, `el("connection").hidden=true`} {
							if !strings.Contains(body, text) {
								t.Fatalf("missing integrated auth behavior %s", text)
							}
						}
					}
					if path == "/builder/style.css" {
						for _, text := range []string{"#f4f6fa", "#17243b", "#4361d8", "#10161c", "#17202a", "#91a5ff", `"Sora"`, `"IBM Plex Mono"`, "border-radius:14px"} {
							if !strings.Contains(body, text) || !strings.Contains(strings.ReplaceAll(frontendHTML, " ", ""), strings.ReplaceAll(text, " ", "")) {
								t.Fatalf("shared VM style missing %s", text)
							}
						}
					}
				}
			}
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			if !strings.Contains(w.Body.String(), "const builderEnabled = "+map[bool]string{true: "true", false: "false"}[tc.enabled]) || strings.Contains(w.Body.String(), "__BUILDER_ENABLED__") {
				t.Fatal("incorrect VM navigation capability")
			}
		})
	}
}

func TestBuilderDockerfilePresetsMatchExamples(t *testing.T) {
	w := httptest.NewRecorder()
	newHandler(Service{BuilderSocket: "/operator/private.sock"}, proxyTestToken, newConsoleManager()).ServeHTTP(w, httptest.NewRequest("GET", "/builder/dockerfiles.json", nil))
	var presets []struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if w.Code != http.StatusOK {
		t.Fatalf("presets status %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &presets); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("../Dockerfiles/Dockerfile_*")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(presets) || len(presets) != 2 {
		t.Fatalf("expected two example presets, got %d files and %d presets", len(files), len(presets))
	}
	for i, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if presets[i].Name != filepath.Base(file) || presets[i].Content != string(content) {
			t.Fatalf("embedded %s differs from root example; update the embedded copy", file)
		}
	}
}

func TestBuilderNavigationSavesCurrentToken(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "const builderEnabled =")
	if start < 0 {
		t.Fatal("missing builder navigation")
	}
	end := strings.Index(frontendHTML[start:], "updateBuilderNavigation();") + start + len("updateBuilderNavigation();")
	if start < 0 || end <= start {
		t.Fatal("missing builder navigation")
	}
	section := strings.Replace(frontendHTML[start:end], "__BUILDER_ENABLED__", "true", 1)
	section = strings.Replace(section, "__SWITCH_ENABLED__", "false", 1)
	source := `
const assert=require("node:assert/strict"),handlers={},saved={};
const tokenEl={value:"",addEventListener:(event,fn)=>handlers[event]=fn};
const button={addEventListener:(event,fn)=>handlers[event]=fn};
const document={getElementById:()=>button},localStorage={setItem:(k,v)=>saved[k]=v};
let destination;const window={location:{assign:path=>destination=path}};
` + section + `
assert.equal(button.disabled,true);
tokenEl.value="  current-vm-token  ";handlers.input();assert.equal(button.disabled,false);
handlers.click();assert.equal(saved.kubevm_web_token,"current-vm-token");assert.equal(destination,"/builder/");
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("navigation: %v\n%s", err, output)
	}
}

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
	seen := make(chan string, 3)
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
		} else if r.URL.Path == "/api/artifacts/missing.img" {
			http.Error(w, "artifact not found", http.StatusNotFound)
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
	req, _ = http.NewRequest("GET", front.URL+"/api/v1/builder/api/artifacts/missing.img", nil)
	req.Header.Set("Authorization", "Bearer "+proxyTestToken)
	res, err = front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ = io.ReadAll(res.Body)
	if res.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "artifact not found") {
		t.Fatalf("builder error not preserved: %d %q", res.StatusCode, body)
	}
}
