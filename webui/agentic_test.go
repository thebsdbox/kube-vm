package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/pkg/agentic"
)

func agenticTestServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	m, err := agentic.NewManager(agentic.Options{Dir: t.TempDir(), Backend: agentic.Backend{
		Start:   func(uid string, _ map[string]any) (string, error) { return uid, nil },
		Examine: func(string) (control.VMDetails, error) { return control.VMDetails{}, errors.New("unknown uid") },
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	srv := httptest.NewServer(newHandler(Service{Agentic: m}, token, newConsoleManager()))
	t.Cleanup(srv.Close)
	return srv
}

func agenticRequest(t *testing.T, method, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s: %s", method, url, raw)
	}
	return resp.StatusCode, out
}

func TestAgenticAPIRequiresConfiguredToken(t *testing.T) {
	open := agenticTestServer(t, "")
	if code, _ := agenticRequest(t, "GET", open.URL+"/api/v1/agentic", "", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("tokenless server returned %d", code)
	}

	srv := agenticTestServer(t, "s3cret")
	for _, path := range []string{"/api/v1/agentic", "/api/v1/agentic/shell/poll?id=x&console_mode=ro", "/api/v1/agentic/audit", "/api/v1/agentic/sessions/models?id=x&agent=copilot"} {
		if code, _ := agenticRequest(t, "GET", srv.URL+path, "", ""); code != http.StatusUnauthorized {
			t.Fatalf("%s without token returned %d", path, code)
		}
	}
	code, body := agenticRequest(t, "GET", srv.URL+"/api/v1/agentic", "s3cret", "")
	if code != http.StatusOK || body["catalog"] == nil {
		t.Fatalf("overview = %d %v", code, body)
	}
}

func TestAgenticAPISecretsAndValidation(t *testing.T) {
	srv := agenticTestServer(t, "tok")
	value := "sk-ant-valuevalue123"
	code, body := agenticRequest(t, "POST", srv.URL+"/api/v1/agentic/secrets", "tok",
		`{"name":"claude","env":"ANTHROPIC_API_KEY","value":"`+value+`"}`)
	if code != http.StatusOK {
		t.Fatalf("put secret = %d %v", code, body)
	}
	raw, _ := json.Marshal(body)
	if bytes.Contains(raw, []byte(value)) {
		t.Fatal("secret value echoed in response")
	}
	if code, _ := agenticRequest(t, "POST", srv.URL+"/api/v1/agentic/secrets", "tok", `{"name":"x","bogus":1}`); code != http.StatusBadRequest {
		t.Fatalf("unknown field returned %d", code)
	}
	if code, _ := agenticRequest(t, "PATCH", srv.URL+"/api/v1/agentic/secrets", "tok", ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH returned %d", code)
	}
	if code, _ := agenticRequest(t, "GET", srv.URL+"/api/v1/agentic/shell/poll?id=missing", "tok", ""); code != http.StatusNotFound {
		t.Fatalf("missing shell returned %d", code)
	}
	if code, body := agenticRequest(t, "GET", srv.URL+"/api/v1/agentic/sessions/models?id=missing&agent=copilot", "tok", ""); code != http.StatusNotFound {
		t.Fatalf("models for a missing session = %d %v", code, body)
	}
	code, body = agenticRequest(t, "GET", srv.URL+"/api/v1/agentic/audit/verify", "tok", "")
	if code != http.StatusOK || body["valid"] != true {
		t.Fatalf("verify = %d %v", code, body)
	}
}
