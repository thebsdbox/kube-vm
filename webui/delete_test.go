package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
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
	for _, want := range []string{
		"if (vm.state === 'stopped') button(actions, 'Delete VM', 'delete'",
		"name === 'delete' ? vm.state !== 'stopped'",
	} {
		if !strings.Contains(frontendHTML, want) {
			t.Fatalf("stopped-only button guard missing: %s", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	start := strings.Index(frontendHTML, "async function deleteVM(uid)")
	end := strings.Index(frontendHTML, "async function pauseVM(")
	if start < 0 || end <= start {
		t.Fatal("delete action missing")
	}
	script := `const assert = require('node:assert/strict');
	let confirmed = false, calls = [], refreshes = 0;
	const window = {confirm(message) { assert.match(message, /Permanently delete/); return confirmed; }};
	const statusEl = {textContent: ''};
	async function api(path, options) { calls.push([path, options.method]); }
	async function refresh() { refreshes++; }
	` + frontendHTML[start:end] + `
	(async () => {
		await deleteVM('guest & name');
		assert.equal(calls.length, 0); assert.equal(refreshes, 0);
		confirmed = true;
		await deleteVM('guest & name');
		assert.deepEqual(calls, [['/api/v1/vms/delete?uid=guest%20%26%20name', 'DELETE']]);
		assert.equal(refreshes, 1); assert.equal(statusEl.textContent, 'deleted guest & name');
		api = async () => { throw new Error('VM is running'); };
		await assert.rejects(() => deleteVM('guest'), /VM is running/);
		assert.equal(refreshes, 1);
	})().catch(err => { console.error(err); process.exitCode = 1; });`
	if output, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("delete frontend: %v\n%s", err, output)
	}
}
