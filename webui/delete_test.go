package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeleteVMEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, method, query, token string
		available                  bool
		err                        error
		status                     int
		wantCall                   bool
	}{
		{name: "success", method: "DELETE", query: "?uid=guest", token: "secret", available: true, status: http.StatusOK, wantCall: true},
		{name: "conflict", method: "DELETE", query: "?uid=guest", token: "secret", available: true, err: errors.New("VM is not stopped"), status: http.StatusConflict, wantCall: true},
		{name: "unauthorized", method: "DELETE", query: "?uid=guest", available: true, status: http.StatusUnauthorized},
		{name: "missing UID", method: "DELETE", token: "secret", available: true, status: http.StatusBadRequest},
		{name: "wrong method", method: "GET", query: "?uid=guest", token: "secret", available: true, status: http.StatusMethodNotAllowed},
		{name: "unsupported", method: "DELETE", query: "?uid=guest", token: "secret", status: http.StatusNotImplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			svc := Service{}
			if tc.available {
				svc.Delete = func(uid string) error {
					called = true
					if uid != "guest" {
						t.Fatalf("uid=%q", uid)
					}
					return tc.err
				}
			}
			req := httptest.NewRequest(tc.method, "/api/v1/vms/delete"+tc.query, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			newHandler(svc, "secret", nil).ServeHTTP(w, req)
			if w.Code != tc.status || called != tc.wantCall {
				t.Fatalf("status=%d called=%t body=%s", w.Code, called, w.Body.String())
			}
		})
	}
}

func TestDeleteVMFrontendConfirmation(t *testing.T) {
	runNodeModule(t, `import {mockFetch, requests, flush, mount, findButton, lastDialog, answerDialog, toasts} from '@shim';
import {vmActionButtons, deleteVM} from '@js/pages/common.js';

let failDelete = '';
mockFetch(req => {
  if (req.path === '/api/v1/vms/delete') return failDelete ? {status: 409, body: {ok: false, error: failDelete}} : {ok: true};
  if (req.path === '/api/v1/vms') return {ok: true, vms: []};
  return {status: 404, body: {ok: false, error: 'unexpected ' + req.path}};
});
const labels = vm => vmActionButtons(vm).map(b => b.getAttribute('aria-label'));
for (const state of ['running', 'idle', 'paused']) {
  assert.ok(!labels({uid: 'guest', state}).some(l => l.startsWith('Delete')), state + ' VM offers delete');
}
const uid = 'guest & name';
let deleted = 0;
const host = mount(document.createElement('div'));
host.append(...vmActionButtons({uid, state: 'stopped'}, {onDeleted: () => deleted++}));
const del = findButton(host, 'Delete ' + uid);
assert.ok(del, 'stopped VM must offer delete');

del.click();
await flush();
assert.match(lastDialog().textContent, /Permanently delete stopped VM guest & name/);
await answerDialog(false);
assert.equal(requests.length, 0, 'cancel must not send any request');
assert.equal(deleted, 0);

del.click();
await flush();
await answerDialog(true);
await flush();
const sent = requests.filter(r => r.path === '/api/v1/vms/delete');
assert.equal(sent.length, 1);
assert.equal(sent[0].method, 'DELETE');
assert.equal(sent[0].query.uid, uid);
assert.ok(sent[0].url.startsWith('/api/v1/vms/delete?uid=guest'), sent[0].url);
assert.ok(!sent[0].url.includes('&name'), 'uid must be URL-encoded: ' + sent[0].url);
assert.equal(requests.filter(r => r.path === '/api/v1/vms' && r.method === 'GET').length, 1, 'VM list refreshed after delete');
assert.equal(deleted, 1);
assert.ok(toasts().some(t => t.includes('Deleted ' + uid)), toasts().join('|'));

failDelete = 'VM is running';
const before = requests.filter(r => r.path === '/api/v1/vms').length;
const rejected = assert.rejects(deleteVM({uid: 'guest', state: 'stopped'}), /VM is running/);
await answerDialog(true);
await rejected;
assert.equal(requests.filter(r => r.path === '/api/v1/vms').length, before, 'failed delete must not refresh');

del.click();
await flush();
await answerDialog(true);
await flush();
assert.ok(toasts().some(t => t.includes('VM is running')), 'delete error surfaced: ' + toasts().join('|'));
assert.equal(deleted, 1);
`)
}
