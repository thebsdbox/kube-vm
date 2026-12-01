package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"kube-vm/pkg/guestlog"
)

func TestInitLogsEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, method, query, token string
		available                  bool
		err                        error
		status                     int
		wantAfter                  uint64
		wantCall                   bool
	}{
		{name: "success", method: "GET", query: "?uid=guest", token: "secret", available: true, status: http.StatusOK, wantCall: true},
		{name: "cursor", method: "GET", query: "?uid=guest&after=7", token: "secret", available: true, status: http.StatusOK, wantAfter: 7, wantCall: true},
		{name: "unknown VM", method: "GET", query: "?uid=guest", token: "secret", available: true, err: errors.New("vm: instance not found"), status: http.StatusNotFound, wantCall: true},
		{name: "unauthorized", method: "GET", query: "?uid=guest", available: true, status: http.StatusUnauthorized},
		{name: "missing UID", method: "GET", token: "secret", available: true, status: http.StatusBadRequest},
		{name: "bad cursor", method: "GET", query: "?uid=guest&after=-1", token: "secret", available: true, status: http.StatusBadRequest},
		{name: "wrong method", method: "POST", query: "?uid=guest", token: "secret", available: true, status: http.StatusMethodNotAllowed},
		{name: "unsupported", method: "GET", query: "?uid=guest", token: "secret", status: http.StatusNotImplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			svc := Service{}
			if tc.available {
				svc.InitLogs = func(uid string, after uint64) (guestlog.Snapshot, error) {
					called = true
					if uid != "guest" || after != tc.wantAfter {
						t.Fatalf("uid=%q after=%d", uid, after)
					}
					if tc.err != nil {
						return guestlog.Snapshot{}, tc.err
					}
					return guestlog.Snapshot{Enabled: true, Port: 1025, Next: 8, Entries: []guestlog.Entry{{Seq: 8, Level: "ERROR", Message: "<b>mount failed</b>"}}}, nil
				}
			}
			req := httptest.NewRequest(tc.method, "/api/v1/vms/init-logs"+tc.query, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			newHandler(svc, "secret", nil).ServeHTTP(w, req)
			if w.Code != tc.status || called != tc.wantCall {
				t.Fatalf("status=%d called=%t body=%s", w.Code, called, w.Body.String())
			}
			if tc.status == http.StatusMethodNotAllowed && w.Header().Get("Allow") != http.MethodGet {
				t.Fatalf("Allow = %q", w.Header().Get("Allow"))
			}
			if tc.status != http.StatusOK {
				return
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/json" && ct != "application/json; charset=utf-8" {
				t.Fatalf("Content-Type = %q", ct)
			}
			var body struct {
				OK       bool              `json:"ok"`
				UID      string            `json:"uid"`
				InitLogs guestlog.Snapshot `json:"init_logs"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if !body.OK || body.UID != "guest" || body.InitLogs.Next != 8 || len(body.InitLogs.Entries) != 1 || body.InitLogs.Entries[0].Message != "<b>mount failed</b>" {
				t.Fatalf("body = %+v", body)
			}
		})
	}
}

func TestInitLogsFrontendView(t *testing.T) {
	runNodeModule(t, `import {mockFetch, requests, flush, mount, findButton} from '@shim';
import {initLogsView} from '@js/pages/initlogs.js';

let started = '2026-12-01T10:00:00Z';
let logs = [];
let enabled = true;
let dropped = 0;
mockFetch(req => {
  if (req.path !== '/api/v1/vms/init-logs') return {status: 404, body: {ok: false, error: 'unexpected ' + req.path}};
  if (req.query.uid === 'gone') return {status: 404, body: {ok: false, error: 'vm: instance not found'}};
  const after = Number(req.query.after || 0);
  const entries = logs.filter(e => e.seq > after);
  return {ok: true, uid: req.query.uid, init_logs: {enabled, port: enabled ? 1025 : 0, started, dropped, next: logs.length ? logs.at(-1).seq : 0, entries}};
});

const uid = 'guest & <x>';
const view = initLogsView(uid, {interval: 60000});
mount(view.el);
await flush();
assert.equal(requests.at(-1).query.uid, uid, 'uid is URL encoded');
assert.equal(requests.at(-1).query.after, '0');
assert.match(view.el.textContent, /No init errors reported/);
assert.match(view.el.textContent, /vsock port 1025/);

logs = [
  {seq: 1, received: '2026-12-01T10:00:01Z', time: '2026-12-01T10:00:01.250Z', level: 'ERROR', msg: '<img src=x onerror=alert(1)>', attrs: {stage: 'pid1', 'error.op': 'mount'}},
  {seq: 2, received: '2026-12-01T10:00:02Z', level: 'WARN', msg: 'line one\nline two', truncated: true},
];
await view.poll();
assert.equal(requests.at(-1).query.after, '0');
let rows = view.el.querySelectorAll('tbody tr');
assert.equal(rows.length, 2);
assert.equal(view.el.querySelectorAll('img').length, 0, 'guest text must not become markup');
assert.match(rows[0].textContent, /<img src=x onerror=alert\(1\)>/);
assert.match(rows[0].textContent, /error\.op=mount stage=pid1/);
assert.ok(rows[0].querySelector('.badge-error'), 'errors use the error badge');
assert.ok(rows[1].querySelector('.badge-warn'));
assert.match(rows[1].textContent, /truncated/);

// Polling only asks for newer records and appends them.
logs.push({seq: 3, received: '2026-12-01T10:00:03Z', level: 'ERROR+2', msg: 'third'});
await view.poll();
assert.equal(requests.at(-1).query.after, '2');
rows = view.el.querySelectorAll('tbody tr');
assert.equal(rows.length, 3);
assert.ok(rows[2].querySelector('.badge-error'), 'offset levels keep their base badge');

// A new buffer (UID started again) resets the cursor and the table.
started = '2026-12-01T11:00:00Z';
dropped = 4;
logs = [{seq: 1, received: '2026-12-01T11:00:01Z', level: 'ERROR', msg: 'second boot'}];
const before = requests.length;
await view.poll();
assert.deepEqual(requests.slice(before).map(r => r.query.after), ['3', '0']);
rows = view.el.querySelectorAll('tbody tr');
assert.equal(rows.length, 1);
assert.match(rows[0].textContent, /second boot/);
assert.match(view.el.textContent, /4 older records were discarded/);

// Manual refresh goes through the same path.
const count = requests.length;
findButton(view.el, 'Refresh').click();
await flush();
assert.equal(requests.length, count + 1);
view.dispose();
await view.poll();
assert.equal(requests.length, count + 1, 'disposed views stop polling');

// Disabled channel and errors are explained.
enabled = false;
logs = [];
const off = initLogsView('plain', {interval: 60000});
await flush();
assert.match(off.el.textContent, /Guest init logs are not enabled/);
off.dispose();
const gone = initLogsView('gone', {interval: 60000});
await flush();
assert.match(gone.el.textContent, /Could not load guest init logs: vm: instance not found/);
gone.dispose();
`)
}
