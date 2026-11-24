package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUIIndexInjectsServerConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		svc  Service
		tok  string
		want []string
	}{
		{"no token", Service{BuilderSocket: "/run/builder.sock", SwitchEnabled: true}, "", []string{`data-builder="false"`, `data-switch="false"`, `data-auth="false"`}},
		{"token", Service{BuilderSocket: "/run/builder.sock", SwitchEnabled: true}, proxyTestToken, []string{`data-builder="true"`, `data-switch="true"`, `data-auth="true"`}},
		{"token without builder or switch", Service{}, proxyTestToken, []string{`data-builder="false"`, `data-switch="false"`, `data-auth="true"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			newHandler(tc.svc, tc.tok, newConsoleManager()).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d", w.Code)
			}
			body := w.Body.String()
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("index missing %s", want)
				}
			}
			if strings.Contains(body, "__") {
				t.Error("index still contains a placeholder")
			}
			for _, want := range []string{`src="/assets/js/app.js"`, `href="/assets/app.css"`, `id="app"`, `id="toasts"`} {
				if !strings.Contains(body, want) {
					t.Errorf("index missing %s", want)
				}
			}
			if strings.Contains(body, "<script>") || strings.Contains(body, "<style") || strings.Contains(body, "style=") {
				t.Error("index contains inline script or style, which the CSP forbids")
			}
			assertUIHeaders(t, w, "text/html; charset=utf-8")
		})
	}
	w := httptest.NewRecorder()
	newHandler(Service{}, "", newConsoleManager()).ServeHTTP(w, httptest.NewRequest("GET", "/missing", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown path status = %d", w.Code)
	}
}

func assertUIHeaders(t *testing.T, w *httptest.ResponseRecorder, contentType string) {
	t.Helper()
	if got := w.Header().Get("Content-Type"); got != contentType {
		t.Errorf("Content-Type = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self'", "style-src 'self'", "object-src 'none'", "frame-ancestors 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q missing %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows unsafe sources: %q", csp)
	}
}

func TestUIConsolePage(t *testing.T) {
	w := httptest.NewRecorder()
	newHandler(Service{}, proxyTestToken, newConsoleManager()).ServeHTTP(w, httptest.NewRequest("GET", "/console?console_session=abc&console_mode=ro", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	want, err := staticAsset("console.html")
	if err != nil {
		t.Fatal(err)
	}
	if w.Body.String() != string(want) {
		t.Fatal("/console did not serve console.html")
	}
	if !strings.Contains(w.Body.String(), "/assets/js/console-page.js") {
		t.Fatal("console page does not load console-page.js")
	}
	assertUIHeaders(t, w, "text/html; charset=utf-8")
}

func TestUIAssets(t *testing.T) {
	h := newHandler(Service{}, proxyTestToken, newConsoleManager())
	for path, contentType := range map[string]string{
		"/assets/app.css":            "text/css",
		"/assets/js/app.js":          "javascript",
		"/assets/js/terminal.js":     "javascript",
		"/assets/js/pages/create.js": "javascript",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s status = %d", path, w.Code)
			continue
		}
		if got := w.Header().Get("Content-Type"); !strings.Contains(got, contentType) {
			t.Errorf("%s Content-Type = %q, want %q", path, got, contentType)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s Cache-Control = %q", path, got)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s nosniff = %q", path, got)
		}
	}
	for _, path := range []string{"/assets/index.html", "/assets/console.html", "/assets/", "/assets/js/", "/assets/missing.js", "/assets/js/../index.html"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code >= 300 && w.Code < 400 {
			// The mux cleans dot segments with a redirect; the target must still be hidden.
			loc := w.Header().Get("Location")
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", loc, nil))
		}
		if w.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404", path, w.Code)
		}
		if strings.Contains(w.Body.String(), "__BUILDER_ENABLED__") || strings.Contains(w.Body.String(), "<a href=") {
			t.Errorf("%s exposed raw template or directory listing", path)
		}
	}
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/assets/app.css", strings.NewReader("x")))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /assets/app.css status = %d", method, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("HEAD", "/assets/app.css", nil))
	if w.Code != http.StatusOK {
		t.Errorf("HEAD status = %d", w.Code)
	}
}

// uiShellScript boots app.js against a fake daemon with one running VM.
const uiShellScript = `
import {setBodyConfig, mockFetch, flush, doc, setURL} from '@shim';
setBodyConfig({builder: true, switchEnabled: true, auth: false});
setURL('http://kube-vm.test/#/');
mockFetch(req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms: [{uid: 'vm1', state: 'running', num_cpu: 2, mem_mib: 512}], daemon: {state: 'running', uptime_sec: 5}};
  return {ok: true};
});
const app = await import('@js/app.js');
await flush(20);
const crumbs = () => doc.querySelector('.crumbs');
const title = () => doc.querySelector('.page-title').textContent;
`

func TestUIShellBreadcrumbs(t *testing.T) {
	runNodeModule(t, uiShellScript+`
assert.equal(title(), 'Dashboard');
assert.equal(crumbs().textContent, 'Overview');
assert.ok(!crumbs().textContent.includes('null'));
assert.equal(doc.title, 'Dashboard · kube-vm');

app.navigate('/machines/vm1');
await flush(20);
assert.equal(title(), 'vm1');
assert.equal(crumbs().textContent, 'Machines/vm1');
assert.ok(!crumbs().innerHTML.includes('null'), crumbs().innerHTML);
assert.equal(crumbs().querySelector('a').getAttribute('href'), '#/machines');
assert.equal(crumbs().querySelectorAll('.crumb-sep').length, 1);

for (const route of ['/machines', '/create', '/library', '/automation', '/network', '/ports', '/security', '/settings']) {
  app.navigate(route);
  await flush(20);
  assert.ok(crumbs().textContent.length > 0, route);
  assert.ok(!crumbs().textContent.includes('null'), route + ': ' + crumbs().textContent);
  assert.ok(!crumbs().textContent.includes('undefined'), route);
}
`)
}
