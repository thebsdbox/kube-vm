package webui

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/pkg/memorycrypt"
)

func TestMemoryKeysAuthenticationAndValidation(t *testing.T) {
	const secret = "never-log-or-reflect-this-key"
	for _, tt := range []struct {
		name, token, auth, method, body string
		tls                             bool
		want                            int
	}{
		{"no-token", "", "", "GET", "", false, 503},
		{"blank-token", "  ", "", "GET", "", false, 503},
		{"missing-auth", "token", "", "GET", "", false, 401},
		{"wrong-auth", "token", "wrong", "POST", `{"operation":"generate"}`, false, 401},
		{"delete-method", "token", "token", "DELETE", "", false, 405},
		{"invalid-json", "token", "token", "POST", `{`, false, 400},
		{"null", "token", "token", "POST", `null`, false, 400},
		{"missing-operation", "token", "token", "POST", `{}`, false, 400},
		{"post-status", "token", "token", "POST", `{"operation":"status"}`, false, 400},
		{"export", "token", "token", "POST", `{"operation":"export"}`, false, 400},
		{"delete", "token", "token", "POST", `{"operation":"delete","id":"old"}`, false, 400},
		{"disable", "token", "token", "POST", `{"operation":"disable"}`, false, 400},
		{"unknown-field", "token", "token", "POST", `{"operation":"generate","secret":"` + secret + `"}`, false, 400},
		{"extra-object", "token", "token", "POST", `{"operation":"generate"}{}`, false, 400},
		{"too-large", "token", "token", "POST", `{"operation":"generate","key":"` + strings.Repeat("x", 5000) + `"}`, false, 400},
		{"trailing-too-large", "token", "token", "POST", `{"operation":"generate"}` + strings.Repeat(" ", 5000), false, 400},
		{"generate-with-key", "token", "token", "POST", `{"operation":"generate","key":"` + secret + `"}`, false, 400},
		{"activate-no-id", "token", "token", "POST", `{"operation":"activate"}`, false, 400},
		{"activate-blank-id", "token", "token", "POST", `{"operation":"activate","id":" "}`, false, 400},
		{"activate-wrong-type", "token", "token", "POST", `{"operation":"activate","id":42}`, false, 400},
		{"import-loopback-http", "token", "token", "POST", `{"operation":"import","key":"` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `"}`, false, 403},
		{"import-missing-key", "token", "token", "POST", `{"operation":"import"}`, true, 400},
		{"import-invalid-base64", "token", "token", "POST", `{"operation":"import","key":"` + secret + `"}`, true, 400},
		{"import-short", "token", "token", "POST", `{"operation":"import","key":"YQ=="}`, true, 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handler := newHandler(Service{}, tt.token, newConsoleManager())
			r := httptest.NewRequest(tt.method, "http://127.0.0.1/api/v1/memory-keys", strings.NewReader(tt.body))
			if tt.auth != "" {
				r.Header.Set("Authorization", "Bearer "+tt.auth)
			}
			// Forwarded HTTPS must not bypass the direct TLS requirement.
			r.Header.Set("X-Forwarded-Proto", "https")
			if tt.tls {
				r.TLS = &tls.ConnectionState{}
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tt.want, w.Body)
			}
			if w.Header().Get("Cache-Control") != "no-store" || !json.Valid(w.Body.Bytes()) {
				t.Fatal("expected no-store JSON response")
			}
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("response reflected key material")
			}
		})
	}
}

func TestMemoryKeysGetStatus(t *testing.T) {
	previous := memorycrypt.Default
	memorycrypt.Default = &memorycrypt.Manager{}
	t.Cleanup(func() { memorycrypt.Default = previous })
	r := httptest.NewRequest(http.MethodGet, "/api/v1/memory-keys", nil)
	r.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	newHandler(Service{}, "token", newConsoleManager()).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
	var response struct {
		OK         bool                `json:"ok"`
		MemoryKeys *memorycrypt.Status `json:"memory_keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || !response.OK || response.MemoryKeys == nil {
		t.Fatalf("invalid status response: %s", w.Body)
	}
}
