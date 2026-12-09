package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStartStoppedDoesNotApplyLaunchDefaults(t *testing.T) {
	for _, body := range []struct{ contentType, body string }{
		{"application/json", `{"uid":"guest"}`},
		{"application/x-www-form-urlencoded", "uid=guest"},
	} {
		called := false
		svc := Service{
			DefaultStartPayload: func() map[string]any { t.Fatal("restart used defaults"); return nil },
			Start: func(uid string, payload map[string]any) (string, error) {
				called = true
				if uid != "guest" || len(payload) != 0 {
					t.Fatalf("restart request: %q, %v", uid, payload)
				}
				return uid, nil
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start", strings.NewReader(body.body))
		req.Header.Set("Content-Type", body.contentType)
		w := httptest.NewRecorder()
		newHandler(svc, "", nil).ServeHTTP(w, req)
		if w.Code != http.StatusOK || !called {
			t.Fatalf("restart response: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestStartStoppedFrontend(t *testing.T) {
	runNodeModule(t, `import {mockFetch, requests, flush, mount, findButton} from '@shim';
import {vmActionButtons} from '@js/pages/common.js';
mockFetch(req => req.path === '/api/v1/vms/start' ? {ok: true, uid: 'guest'} : {ok: true, vms: []});
const host = mount(document.createElement('div'));
host.append(...vmActionButtons({uid: 'guest', state: 'stopped'}));
findButton(host, 'Start guest').click();
await flush();
const sent = requests.find(r => r.path === '/api/v1/vms/start');
assert.equal(sent.method, 'POST');
assert.deepEqual(sent.body, {uid: 'guest'});
for (const state of ['running', 'idle', 'paused']) {
  assert.ok(!vmActionButtons({uid: 'guest', state}).some(b => b.getAttribute('aria-label') === 'Start guest'));
}
`)
}
