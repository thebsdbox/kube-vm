package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestActivityTimeoutAPI(t *testing.T) {
	for _, tc := range []struct {
		method, body, token string
		status              int
		timeout             time.Duration
		fail                bool
	}{
		{"POST", `{"uid":"vm","activity_timeout":"5m"}`, "secret", 200, 5 * time.Minute, false},
		{"POST", `{"uid":"vm","activity_timeout":"0"}`, "secret", 200, 0, false},
		{"GET", "", "secret", 405, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":"5m"}`, "", 401, 0, false},
		{"POST", `{"uid":"vm"}`, "secret", 400, 0, false},
		{"POST", `{"activity_timeout":"5m"}`, "secret", 400, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":"-1s"}`, "secret", 400, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":5}`, "secret", 400, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":null}`, "secret", 400, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":"5m","extra":true}`, "secret", 400, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":"5m"} {}`, "secret", 400, 0, false},
		{"POST", `null`, "secret", 400, 0, false},
		{"POST", `{"uid":"vm","activity_timeout":"5m"}`, "secret", 400, 5 * time.Minute, true},
	} {
		t.Run(tc.method+"/"+tc.body+"/"+tc.token, func(t *testing.T) {
			calls := 0
			handler := newHandler(Service{SetActivityTimeout: func(uid string, timeout time.Duration) error {
				calls++
				if uid != "vm" || timeout != tc.timeout {
					t.Errorf("uid=%s timeout=%s", uid, timeout)
				}
				if tc.fail {
					return errors.New("VM is stopped")
				}
				return nil
			}}, "secret", nil)
			req := httptest.NewRequest(tc.method, "/api/v1/vms/activity-timeout", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			wantCalls := 0
			if tc.status == 200 || tc.fail {
				wantCalls = 1
			}
			if resp.Code != tc.status || calls != wantCalls {
				t.Fatalf("status=%d body=%s calls=%d", resp.Code, resp.Body, calls)
			}
		})
	}
	resp := httptest.NewRecorder()
	newHandler(Service{}, "", nil).ServeHTTP(resp, httptest.NewRequest("POST", "/api/v1/vms/activity-timeout",
		strings.NewReader(`{"uid":"vm","activity_timeout":"0"}`)))
	if resp.Code != http.StatusNotImplemented {
		t.Fatalf("unavailable policy: %d %s", resp.Code, resp.Body)
	}
}

func TestActivityTimeoutStartForm(t *testing.T) {
	for _, contentType := range []string{"application/json", "application/x-www-form-urlencoded"} {
		body := `{"uid":"vm","activity_timeout":"5m"}`
		if contentType != "application/json" {
			body = "uid=vm&activity_timeout=5m"
		}
		req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		uid, payload, err := parseStartRequest(req)
		if err != nil || uid != "vm" || payload["activity_timeout"] != "5m" {
			t.Fatalf("uid=%s payload=%v err=%v", uid, payload, err)
		}
	}
}
