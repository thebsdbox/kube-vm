package webui

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/switchclient"
)

func TestSwitchManagementAPI(t *testing.T) {
	type methodKey struct{}
	var calls int
	fail := false
	svc := Service{
		SwitchEnabled: true,
		ListSwitchPorts: func(context.Context) ([]switchclient.Port, error) {
			calls++
			if fail {
				return nil, errors.New("socket offline")
			}
			return []switchclient.Port{{ID: "guest.eth1", Interface: "tap1", MAC: "02:00:00:00:00:01", IfIndex: 2}}, nil
		},
		SetSwitchPort: func(ctx context.Context, uid string, index int, connected bool, guestMAC string) error {
			calls++
			if uid != "guest" || index != 1 {
				t.Errorf("wrong target %q / %d", uid, index)
			}
			if guestMAC != "" && guestMAC != "02:00:00:00:00:01" {
				t.Errorf("wrong guest MAC %q", guestMAC)
			}
			if fail {
				return errors.New("registration conflict")
			}
			if connected != (ctx.Value(methodKey{}) == http.MethodPost) {
				t.Error("wrong operation")
			}
			return nil
		},
	}
	for _, tc := range []struct {
		method, body, auth string
		want               int
	}{
		{"GET", "", "", 401},
		{"POST", `{"uid":"guest","nic_index":1}`, "", 401},
		{"DELETE", `{"uid":"guest","nic_index":1}`, "", 401},
		{"GET", "", "secret", 200},
		{"POST", `{"uid":"guest","nic_index":1}`, "secret", 200},
		{"POST", `{"uid":"guest","nic_index":1,"guest_mac":"02:00:00:00:00:01"}`, "secret", 200},
		{"DELETE", `{"uid":"guest","nic_index":1}`, "secret", 200},
		{"PUT", "", "secret", 405},
		{"POST", `{"uid":"guest"}`, "secret", 400},
		{"POST", `{"uid":"guest","nic_index":-1}`, "secret", 400},
		{"POST", `{"uid":"guest","nic_index":1.5}`, "secret", 400},
		{"POST", `{"uid":"guest","nic_index":1,"interface":"tap-host"}`, "secret", 400},
		{"DELETE", `{"uid":"guest","nic_index":1} {}`, "secret", 400},
		{"POST", `null`, "secret", 400},
		{"POST", strings.Repeat(" ", 4097), "secret", 400},
	} {
		r := httptest.NewRequest(tc.method, "/api/v1/switch/ports", strings.NewReader(tc.body))
		r = r.WithContext(context.WithValue(r.Context(), methodKey{}, tc.method))
		r.Header.Set("Authorization", "Bearer "+tc.auth)
		w := httptest.NewRecorder()
		newHandler(svc, "secret", nil).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s: %d %s", tc.method, tc.body, w.Code, w.Body.String())
		}
		if w.Code == 200 && tc.method == "GET" && !strings.Contains(w.Body.String(), `"interface":"tap1"`) {
			t.Error("port list missing")
		}
	}
	if calls != 4 {
		t.Fatalf("unexpected callbacks: %d", calls)
	}
	fail = true
	for _, method := range []string{"GET", "POST", "DELETE"} {
		r := httptest.NewRequest(method, "/api/v1/switch/ports", strings.NewReader(`{"uid":"guest","nic_index":1}`))
		r.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		newHandler(svc, "secret", nil).ServeHTTP(w, r)
		want := 400
		if method == "GET" {
			want = 502
		}
		if w.Code != want || !strings.Contains(w.Body.String(), `"ok":false`) {
			t.Errorf("failure lost: %d %s", w.Code, w.Body.String())
		}
	}
	for _, token := range []string{"", "secret"} {
		svc.SwitchEnabled = token == ""
		r := httptest.NewRequest("GET", "/api/v1/switch/ports", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		newHandler(svc, token, nil).ServeHTTP(w, r)
		if w.Code != 503 {
			t.Errorf("unconfigured switch exposed: %d", w.Code)
		}
	}
}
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
			want := `data-switch="true"`
			if tc.token == "" || !tc.enabled {
				want = `data-switch="false"`
			}
			if !strings.Contains(page.Body.String(), want) {
				t.Fatalf("switch UI state missing: %s", want)
			}
			for asset, texts := range map[string][]string{
				"js/pages/create.js":  {"kube-vm-switch", "Register on the layer-2 switch at launch", "Switch not configured"},
				"js/pages/network.js": {"kube_vm.switch_socket"},
			} {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", "/assets/"+asset, nil))
				for _, text := range texts {
					if !strings.Contains(w.Body.String(), text) {
						t.Fatalf("%s missing switch guidance %q", asset, text)
					}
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
