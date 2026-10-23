package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImageVerificationAPI(t *testing.T) {
	calls := 0
	svc := Service{
		BaseDisks: func() []string { return []string{"/bases/test.img"} },
		ImagePolicy: func() (ImagePolicy, error) {
			return ImagePolicy{Required: true, TrustedKeys: 2, MaxBytes: 1024}, nil
		},
		VerifyBaseDisk: func(disk string) (ImageVerification, error) {
			calls++
			return ImageVerification{Verified: true, SHA256: "abc", Length: 42}, nil
		},
	}
	for _, tc := range []struct {
		name, method, path, body, token string
		status                          int
	}{
		{"policy auth", "GET", "/api/v1/disks/policy", "", "", 401},
		{"verify auth", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/test.img"}`, "", 401},
		{"policy method", "POST", "/api/v1/disks/policy", "", "secret", 405},
		{"verify method", "GET", "/api/v1/disks/base/verify", "", "secret", 405},
		{"policy", "GET", "/api/v1/disks/policy", "", "secret", 200},
		{"malformed", "POST", "/api/v1/disks/base/verify", "{", "secret", 400},
		{"missing", "POST", "/api/v1/disks/base/verify", "{}", "secret", 400},
		{"null", "POST", "/api/v1/disks/base/verify", "null", "secret", 400},
		{"override", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/test.img","required":false}`, "secret", 400},
		{"keys", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/test.img","trusted_keys":[]}`, "secret", 400},
		{"trailing", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/test.img"} {}`, "secret", 400},
		{"oversize", "POST", "/api/v1/disks/base/verify", `{"disk":"` + strings.Repeat("x", 4096) + `"}`, "secret", 400},
		{"URL", "POST", "/api/v1/disks/base/verify", `{"disk":"http://localhost/image"}`, "secret", 400},
		{"traversal", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/../secret"}`, "secret", 400},
		{"unknown", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/unknown.img"}`, "secret", 400},
		{"success", "POST", "/api/v1/disks/base/verify", `{"disk":"/bases/test.img"}`, "secret", 200},
		{"legacy disks", "GET", "/api/v1/disks/base", "", "secret", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			newHandler(svc, "secret", nil).ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.name == "success" && !strings.Contains(rec.Body.String(), `"verified":true`) {
				t.Fatal(rec.Body.String())
			}
			if tc.name == "legacy disks" && !strings.Contains(rec.Body.String(), `"disks":["/bases/test.img"]`) {
				t.Fatal(rec.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("verification called %d times", calls)
	}
	for _, tc := range []struct {
		name string
		svc  Service
		path string
		code int
	}{
		{"missing policy callback", Service{}, "/api/v1/disks/policy", 501},
		{"missing verify callback", Service{}, "/api/v1/disks/base/verify", 501},
		{"invalid policy", Service{ImagePolicy: func() (ImagePolicy, error) { return ImagePolicy{}, errors.New("bad policy") }}, "/api/v1/disks/policy", 400},
		{"unsigned result", Service{BaseDisks: svc.BaseDisks, VerifyBaseDisk: func(string) (ImageVerification, error) { return ImageVerification{}, nil }}, "/api/v1/disks/base/verify", 400},
		{"busy", Service{BaseDisks: svc.BaseDisks, VerifyBaseDisk: func(string) (ImageVerification, error) {
			return ImageVerification{}, ErrImageVerificationBusy
		}}, "/api/v1/disks/base/verify", 409},
		{"verify error", Service{BaseDisks: svc.BaseDisks, VerifyBaseDisk: func(string) (ImageVerification, error) {
			return ImageVerification{}, errors.New("bad signature")
		}}, "/api/v1/disks/base/verify", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method := http.MethodPost
			if tc.path == "/api/v1/disks/policy" {
				method = http.MethodGet
			}
			rec := httptest.NewRecorder()
			newHandler(tc.svc, "", nil).ServeHTTP(rec, httptest.NewRequest(method, tc.path, strings.NewReader(`{"disk":"/bases/test.img"}`)))
			if rec.Code != tc.code {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
