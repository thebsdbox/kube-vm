package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStandaloneUI(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/", "/app.js", "/style.css", "/dockerfiles.json"} {
		w := httptest.NewRecorder()
		s.Handler(true).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		if strings.Contains(w.Body.String(), testToken) || strings.Contains(w.Body.String(), s.config.KeyPath) {
			t.Fatal("operator configuration leaked into public assets")
		}
		if path == "/" && !strings.Contains(w.Body.String(), `data-integrated="false"`) {
			t.Fatal("standalone page did not retain its own auth mode")
		}
		if path == "/app.js" && !strings.Contains(w.Body.String(), `integrated?"/api/v1/builder/api/":"/api/"`) {
			t.Fatal("standalone default API prefix changed")
		}
	}
}
