package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStopEndpoints(t *testing.T) {
	var calls []string
	handler := newHandler(Service{
		Stop: func(uid string) error {
			calls = append(calls, "graceful:"+uid)
			return nil
		},
		ForceStop: func(uid string) error {
			calls = append(calls, "force:"+uid)
			return nil
		},
	}, "", newConsoleManager())

	for _, path := range []string{"/api/v1/vms/stop?uid=vm1", "/api/v1/vms/kill?uid=vm2"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, resp.Code, resp.Body)
		}
	}
	if len(calls) != 2 || calls[0] != "graceful:vm1" || calls[1] != "force:vm2" {
		t.Fatalf("stop callbacks = %v", calls)
	}
}
