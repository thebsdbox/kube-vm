package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestPromoteConfigAPI(t *testing.T) {
	want := map[string]any{
		"id": "saved-id", "name": "newer name", "source": "template",
		"payload": map[string]any{"kernel": "newer kernel", "vsock": true},
	}
	calls := 0
	handler := newHandler(Service{
		PromoteConfig: func(id string) (map[string]any, error) {
			calls++
			if id != "saved-id" {
				t.Fatalf("promotion id = %q", id)
			}
			return want, nil
		},
		SaveConfig: func(map[string]any) (map[string]any, error) {
			t.Fatal("promotion must not resave a browser payload")
			return nil, nil
		},
	}, "secret", newConsoleManager())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/configs/promote", strings.NewReader(`{"id":" saved-id "}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	var body struct {
		OK     bool           `json:"ok"`
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusOK || calls != 1 || !body.OK || !reflect.DeepEqual(body.Config, want) {
		t.Fatalf("status=%d calls=%d body=%s", resp.Code, calls, resp.Body.String())
	}
}

func TestPromoteConfigAPIRejections(t *testing.T) {
	for _, tc := range []struct {
		name, method, body                      string
		unsupported, unauthorized, backendError bool
		status, calls                           int
	}{
		{name: "method", method: http.MethodGet, body: `{"id":"saved"}`, status: http.StatusMethodNotAllowed},
		{name: "delete", method: http.MethodDelete, body: `{"id":"saved"}`, status: http.StatusMethodNotAllowed},
		{name: "unsupported", unsupported: true, body: `{"id":"saved"}`, status: http.StatusNotImplemented},
		{name: "unauthorized", unauthorized: true, body: `{"id":"saved"}`, status: http.StatusUnauthorized},
		{name: "empty body", status: http.StatusBadRequest},
		{name: "malformed", body: `{`, status: http.StatusBadRequest},
		{name: "missing id", body: `{}`, status: http.StatusBadRequest},
		{name: "blank id", body: `{"id":" \t "}`, status: http.StatusBadRequest},
		{name: "null", body: `null`, status: http.StatusBadRequest},
		{name: "null id", body: `{"id":null}`, status: http.StatusBadRequest},
		{name: "numeric id", body: `{"id":123}`, status: http.StatusBadRequest},
		{name: "boolean id", body: `{"id":true}`, status: http.StatusBadRequest},
		{name: "object id", body: `{"id":{}}`, status: http.StatusBadRequest},
		{name: "array", body: `[]`, status: http.StatusBadRequest},
		{name: "trailing JSON", body: `{"id":"saved"} {}`, status: http.StatusBadRequest},
		{name: "trailing garbage", body: `{"id":"saved"} invalid`, status: http.StatusBadRequest},
		{name: "oversize", body: `{"id":"` + strings.Repeat("x", 4096) + `"}`, status: http.StatusBadRequest},
		{name: "backend rejection", body: `{"id":"saved"}`, backendError: true, status: http.StatusBadRequest, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			svc := Service{}
			if !tc.unsupported {
				svc.PromoteConfig = func(string) (map[string]any, error) {
					calls++
					if tc.backendError {
						return nil, errors.New("config cannot be promoted")
					}
					return nil, nil
				}
			}
			method := tc.method
			if method == "" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, "/api/v1/configs/promote", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if !tc.unauthorized {
				req.Header.Set("Authorization", "Bearer secret")
			}
			resp := httptest.NewRecorder()
			newHandler(svc, "secret", newConsoleManager()).ServeHTTP(resp, req)
			var body struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if resp.Code != tc.status || calls != tc.calls || body.OK || body.Error == "" {
				t.Fatalf("status=%d want=%d calls=%d want=%d body=%s", resp.Code, tc.status, calls, tc.calls, resp.Body.String())
			}
		})
	}
}

func TestSaveConfigAPIImportOnlyPassthrough(t *testing.T) {
	for _, importOnly := range []bool{false, true} {
		calls := 0
		handler := newHandler(Service{SaveConfig: func(item map[string]any) (map[string]any, error) {
			calls++
			flag, present := item["import_only"]
			if present != importOnly || (present && flag != true) {
				t.Fatalf("unexpected import_only: %#v", item)
			}
			return item, nil
		}}, "", newConsoleManager())
		body := `{"id":"legacy","payload":{"kernel":"old"}}`
		if importOnly {
			body = `{"id":"legacy","payload":{"kernel":"old"},"import_only":true}`
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/configs/global", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK || calls != 1 {
			t.Fatalf("importOnly=%v status=%d calls=%d", importOnly, resp.Code, calls)
		}
	}
}
