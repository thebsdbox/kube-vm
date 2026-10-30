package webui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSwitchSelectionRequiresConfiguredWebToken(t *testing.T) {
	var calls int
	payload := `{"nics":[{"tap":"tap0","mac":"02:00:00:00:00:01","switch":true}]}`
	for _, tc := range []struct {
		name, token string
		enabled     bool
		want        int
	}{
		{"enabled", "secret", true, http.StatusOK},
		{"no socket", "secret", false, http.StatusBadRequest},
		{"no token", "", true, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := Service{SwitchEnabled: tc.enabled, Start: func(uid string, values map[string]any) (string, error) {
				calls++
				if !switchRequested(values) {
					t.Fatal("switch option not passed to VM")
				}
				return "guest", nil
			}}
			h := newHandler(svc, tc.token, newConsoleManager())
			page := httptest.NewRecorder()
			h.ServeHTTP(page, httptest.NewRequest("GET", "/", nil))
			want := "const switchEnabled = true;"
			if tc.token == "" || !tc.enabled {
				want = "const switchEnabled = false;"
			}
			if !strings.Contains(page.Body.String(), want) {
				t.Fatalf("switch UI state missing: %s", want)
			}
			for _, text := range []string{"Add to kube-vm-switch before boot", "switch-availability", "kube_vm.switch_socket"} {
				if !strings.Contains(page.Body.String(), text) {
					t.Fatalf("launch form missing switch guidance %q", text)
				}
			}
			r := httptest.NewRequest("POST", "/api/v1/vms/start", bytes.NewBufferString(payload))
			r.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("start status %d: %s", w.Code, w.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("start called %d times", calls)
	}
}
