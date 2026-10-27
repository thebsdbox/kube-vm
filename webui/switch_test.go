package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/switchclient"
)

func TestSwitchRegistrationAPI(t *testing.T) {
	called := 0
	svc := Service{RegisterSwitch: func(uid, mac string) (switchclient.Port, error) {
		called++
		if uid != "guest" || mac != "02:00:00:00:01:23" {
			t.Errorf("unexpected registration: %q, %q", uid, mac)
		}
		return switchclient.Port{ID: uid + ".eth0", Interface: "tap0", MAC: mac, IfIndex: 7}, nil
	}}
	handler := newHandler(svc, "secret", newConsoleManager())
	request := func(method, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/vms/switch/register", bytes.NewBufferString(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	valid := `{"uid":"guest","mac":"02:00:00:00:01:23"}`
	if got := request("POST", "", valid).Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthorized registration: %d", got)
	}
	for _, invalid := range []string{`{}`, valid + valid, `{"uid":"guest","mac":"02:00:00:00:01:23","socket":"/evil"}`, strings.Repeat("x", 4097)} {
		if got := request("POST", "secret", invalid).Code; got != http.StatusBadRequest {
			t.Fatalf("invalid request %q: %d", invalid[:min(len(invalid), 80)], got)
		}
	}
	if got := request("GET", "secret", valid).Code; got != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", got)
	}
	if called != 0 {
		t.Fatalf("invalid requests registered %d ports", called)
	}
	result := request("POST", "secret", valid)
	if result.Code != http.StatusOK {
		t.Fatalf("registration: %d %s", result.Code, result.Body.String())
	}
	var response struct {
		Port switchclient.Port `json:"port"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &response); err != nil || response.Port.IfIndex != 7 {
		t.Fatalf("response: %+v, %v", response, err)
	}
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(page.Body.String(), "const switchEnabled = true;") {
		t.Fatal("configured switch was not exposed in UI")
	}
	disabled := newHandler(Service{}, "secret", newConsoleManager())
	page = httptest.NewRecorder()
	disabled.ServeHTTP(page, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(page.Body.String(), "const switchEnabled = false;") {
		t.Fatal("unconfigured switch action was exposed in UI")
	}
	anonymous := newHandler(svc, "", newConsoleManager())
	page = httptest.NewRecorder()
	anonymous.ServeHTTP(page, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(page.Body.String(), "const switchEnabled = false;") {
		t.Fatal("unauthenticated switch action was exposed in UI")
	}
	unauthenticated := httptest.NewRecorder()
	anonymous.ServeHTTP(unauthenticated, httptest.NewRequest("POST", "/api/v1/vms/switch/register", bytes.NewBufferString(valid)))
	if unauthenticated.Code != http.StatusNotImplemented || called != 1 {
		t.Fatalf("unauthenticated registration: %d calls=%d", unauthenticated.Code, called)
	}
}
