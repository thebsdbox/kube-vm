package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestPauseAPIOptions(t *testing.T) {
	for _, tc := range []struct {
		body string
		opts control.PauseOptions
	}{
		{"", control.PauseOptions{}},
		{`{}`, control.PauseOptions{}},
		{`{"to_disk":false,"wake_on_network":false}`, control.PauseOptions{}},
		{`{"to_disk":true}`, control.PauseOptions{ToDisk: true}},
		{`{"wake_on_network":true}`, control.PauseOptions{WakeOnNetwork: true}},
		{`{"to_disk":true,"wake_on_network":true}`, control.PauseOptions{ToDisk: true, WakeOnNetwork: true}},
	} {
		t.Run(tc.body, func(t *testing.T) {
			calls := 0
			handler := newHandler(Service{PauseWithOptions: func(uid string, opts control.PauseOptions) error {
				calls++
				if uid != "vm" || opts != tc.opts {
					t.Errorf("uid=%q opts=%+v want=%+v", uid, opts, tc.opts)
				}
				return nil
			}}, "", newConsoleManager())
			req := httptest.NewRequest("POST", "/api/v1/vms/pause?uid=vm", strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != http.StatusOK || calls != 1 {
				t.Fatalf("status=%d body=%s calls=%d", resp.Code, resp.Body, calls)
			}
		})
	}
}

func TestPauseAPIValidation(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "?uid=vm", `{}`, http.StatusMethodNotAllowed},
		{"POST", "", `{}`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{`, http.StatusBadRequest},
		{"POST", "?uid=vm", `null`, http.StatusBadRequest},
		{"POST", "?uid=vm", `[]`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{} {}`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{"to_disk":"true"}`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{"wake_on_network":1}`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{"wake_on_network":null}`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{"to_disk":null}`, http.StatusBadRequest},
		{"POST", "?uid=vm", `{"to_disk":true}`, http.StatusNotImplemented},
	} {
		handler := newHandler(Service{Pause: func(string) error {
			t.Error("invalid options reached pause")
			return nil
		}}, "", newConsoleManager())
		req := httptest.NewRequest(tc.method, "/api/v1/vms/pause"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != tc.status {
			t.Errorf("%+v: status=%d body=%s", tc, resp.Code, resp.Body)
		}
	}
}

func TestPauseAPIQueryAndFormOptions(t *testing.T) {
	for _, tc := range []struct {
		query, body, contentType string
		opts                     control.PauseOptions
		status                   int
	}{
		{"uid=vm&to_disk=true", "", "", control.PauseOptions{ToDisk: true}, http.StatusOK},
		{"uid=vm&wake_on_network=true", "", "", control.PauseOptions{WakeOnNetwork: true}, http.StatusOK},
		{"uid=vm&to_disk=false&wake_on_network=false", "", "", control.PauseOptions{}, http.StatusOK},
		{"uid=vm&to_disk=true&wake_on_network=true", "", "", control.PauseOptions{ToDisk: true, WakeOnNetwork: true}, http.StatusOK},
		{"", "uid=vm&to_disk=true&wake_on_network=false", "application/x-www-form-urlencoded", control.PauseOptions{ToDisk: true}, http.StatusOK},
		{"uid=vm", "wake_on_network=true", "application/x-www-form-urlencoded", control.PauseOptions{WakeOnNetwork: true}, http.StatusOK},
		{"uid=vm&to_disk=true", "wake_on_network=true", "application/x-www-form-urlencoded", control.PauseOptions{ToDisk: true, WakeOnNetwork: true}, http.StatusOK},
		{"uid=vm&to_disk=true", `{"wake_on_network":true}`, "application/json", control.PauseOptions{ToDisk: true, WakeOnNetwork: true}, http.StatusOK},
		{"uid=vm&to_disk=", "", "", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm&to_disk=1", "", "", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm&wake_on_network=yes", "", "", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm&to_disk=true&to_disk=false", "", "", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm&to_disk=true", "to_disk=false", "application/x-www-form-urlencoded", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm&to_disk=true", `{"to_disk":false}`, "application/json", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm", "wake_on_network=null", "application/x-www-form-urlencoded", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm", "to_disk=%zz", "application/x-www-form-urlencoded", control.PauseOptions{}, http.StatusBadRequest},
		{"uid=vm&to_disk=%zz", "", "", control.PauseOptions{}, http.StatusBadRequest},
	} {
		t.Run(tc.query+"/"+tc.body, func(t *testing.T) {
			calls := 0
			handler := newHandler(Service{PauseWithOptions: func(uid string, opts control.PauseOptions) error {
				calls++
				if uid != "vm" || opts != tc.opts {
					t.Errorf("uid=%q opts=%+v want=%+v", uid, opts, tc.opts)
				}
				return nil
			}}, "", newConsoleManager())
			req := httptest.NewRequest("POST", "/api/v1/vms/pause?"+tc.query, strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", resp.Code, tc.status, resp.Body)
			}
			wantCalls := 0
			if tc.status == http.StatusOK {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("calls=%d want=%d", calls, wantCalls)
			}
		})
	}
}

func TestPauseAPILegacyAndErrors(t *testing.T) {
	for _, tc := range []struct {
		svc    Service
		status int
	}{
		{Service{Pause: func(string) error { return nil }}, http.StatusOK},
		{Service{}, http.StatusNotImplemented},
		{Service{PauseWithOptions: func(string, control.PauseOptions) error { return errors.New("failed") }}, http.StatusInternalServerError},
	} {
		req := httptest.NewRequest("POST", "/api/v1/vms/pause", strings.NewReader("uid=vm"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp := httptest.NewRecorder()
		newHandler(tc.svc, "", newConsoleManager()).ServeHTTP(resp, req)
		if resp.Code != tc.status {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body)
		}
	}
}
