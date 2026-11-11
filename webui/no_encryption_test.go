package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestPersistenceAPIEncryptionOptions(t *testing.T) {
	for _, action := range []string{"pause", "save", "restore"} {
		for _, tc := range []struct {
			query, body, contentType string
			want                     bool
		}{
			{"", "", "", false},
			{"", `{"no_encryption":false}`, "application/json", false},
			{"", `{"no_encryption":true}`, "application/json", true},
			{"&no_encryption=true", "", "", true},
			{"&no_encryption=false", "", "", false},
			{"", "no_encryption=true", "application/x-www-form-urlencoded", true},
			{"", "no_encryption=false", "application/x-www-form-urlencoded", false},
		} {
			t.Run(action+"/"+tc.query+tc.body, func(t *testing.T) {
				calls := 0
				svc := Service{Pause: func(string) error { t.Fatal("legacy pause used"); return nil }}
				svc.PauseWithOptions = func(uid string, opts control.PauseOptions) error {
					calls++
					if uid != "vm" || !opts.ToDisk || opts.NoEncryption != tc.want {
						t.Errorf("uid=%q options=%+v", uid, opts)
					}
					return nil
				}
				snapshot := func(uid, path string, opts control.SnapshotOptions) error {
					calls++
					if uid != "vm" || path != "checkpoint" || opts.NoEncryption != tc.want {
						t.Errorf("uid=%q path=%q options=%+v", uid, path, opts)
					}
					return nil
				}
				svc.SaveWithOptions, svc.RestoreWithOptions = snapshot, snapshot
				legacy := func(string, string) error { t.Fatal("legacy snapshot used"); return nil }
				svc.Save, svc.Restore = legacy, legacy
				query := "?uid=vm&path=checkpoint"
				if action == "pause" {
					query += "&to_disk=true"
				}
				req := httptest.NewRequest("POST", "/api/v1/vms/"+action+query+tc.query, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", tc.contentType)
				resp := httptest.NewRecorder()
				newHandler(svc, "", newConsoleManager()).ServeHTTP(resp, req)
				if resp.Code != http.StatusOK || calls != 1 {
					t.Fatalf("status=%d body=%s calls=%d", resp.Code, resp.Body, calls)
				}
			})
		}
	}
}

func TestPersistenceAPIRejectsInvalidEncryptionOptions(t *testing.T) {
	for _, action := range []string{"pause", "save", "restore"} {
		for _, tc := range []struct{ query, body, contentType string }{
			{"", `{"no_encryption":"true"}`, "application/json"},
			{"", `{"no_encryption":1}`, "application/json"},
			{"", `{"no_encryption":null}`, "application/json"},
			{"", `{"no_encryption":[]}`, "application/json"},
			{"", `{"no_encryption":{}}`, "application/json"},
			{"", `{"no_encryption":false,"no_encryption":true}`, "application/json"},
			{"&no_encryption=false", `{"no_encryption":true}`, "application/json"},
			{"&no_encryption=true&no_encryption=false", "", ""},
			{"&no_encryption=true", "no_encryption=false", "application/x-www-form-urlencoded"},
			{"&no_encryption=1", "", ""},
			{"&no_encryption=True", "", ""},
			{"&no_encryption=", "", ""},
			{"&no_encryption=%zz", "", ""},
			{"", "no_encryption=yes", "application/x-www-form-urlencoded"},
			{"", `{} {}`, "application/json"},
			{"", `null`, "application/json"},
			{"", `[]`, "application/json"},
			{"", `{"no_encryption":true`, "application/json"},
			{"", `{"padding":"` + strings.Repeat("x", 4096) + `"}`, "application/json"},
			{"", "padding=" + strings.Repeat("x", 4096), "application/x-www-form-urlencoded"},
			{"&uid=other", "", ""},
			{"", `{"path":"other"}`, "application/json"},
		} {
			t.Run(action+"/"+tc.query+tc.body[:min(len(tc.body), 65)], func(t *testing.T) {
				fail := func() { t.Error("invalid request reached callback") }
				svc := Service{
					PauseWithOptions:   func(string, control.PauseOptions) error { fail(); return nil },
					SaveWithOptions:    func(string, string, control.SnapshotOptions) error { fail(); return nil },
					RestoreWithOptions: func(string, string, control.SnapshotOptions) error { fail(); return nil },
				}
				req := httptest.NewRequest("POST", "/api/v1/vms/"+action+"?uid=vm&path=checkpoint&to_disk=true"+tc.query, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", tc.contentType)
				resp := httptest.NewRecorder()
				newHandler(svc, "", newConsoleManager()).ServeHTTP(resp, req)
				if resp.Code != http.StatusBadRequest {
					t.Fatalf("status=%d body=%s", resp.Code, resp.Body)
				}
			})
		}
	}
}

func TestSnapshotAPILegacyAndErrors(t *testing.T) {
	for _, action := range []string{"save", "restore"} {
		for _, opt := range []string{"", "&no_encryption=false", "&no_encryption=true"} {
			calls := 0
			legacy := func(string, string) error { calls++; return nil }
			svc := Service{Save: legacy, Restore: legacy}
			resp := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/api/v1/vms/"+action+"?uid=vm&path=checkpoint"+opt, nil)
			newHandler(svc, "", newConsoleManager()).ServeHTTP(resp, req)
			wantStatus, wantCalls := http.StatusOK, 1
			if opt == "&no_encryption=true" {
				wantStatus, wantCalls = http.StatusNotImplemented, 0
			}
			if resp.Code != wantStatus || calls != wantCalls {
				t.Fatalf("%s%s: status=%d calls=%d body=%s", action, opt, resp.Code, calls, resp.Body)
			}
		}
		for _, contentType := range []string{"application/json", "application/x-www-form-urlencoded"} {
			body := `{"uid":"vm","path":"checkpoint","no_encryption":true}`
			if contentType != "application/json" {
				body = "uid=vm&path=checkpoint&no_encryption=true"
			}
			failure := func(uid, path string, opts control.SnapshotOptions) error {
				if uid != "vm" || path != "checkpoint" || !opts.NoEncryption {
					t.Fatalf("lost JSON/form fields: %s %s %+v", uid, path, opts)
				}
				return errors.New("authentication failed")
			}
			svc := Service{SaveWithOptions: failure, RestoreWithOptions: failure}
			req := httptest.NewRequest("POST", "/api/v1/vms/"+action, strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			resp := httptest.NewRecorder()
			newHandler(svc, "", newConsoleManager()).ServeHTTP(resp, req)
			if resp.Code != http.StatusInternalServerError || !strings.Contains(resp.Body.String(), "authentication failed") {
				t.Fatalf("authentication error lost: status=%d body=%s", resp.Code, resp.Body)
			}
		}
	}
}

func TestPauseAPIEncryptionRequiresDiskAndSupport(t *testing.T) {
	for _, query := range []string{"no_encryption=true", "no_encryption=true&to_disk=true"} {
		req := httptest.NewRequest("POST", "/api/v1/vms/pause?uid=vm&"+query, nil)
		resp := httptest.NewRecorder()
		svc := Service{Pause: func(string) error { t.Fatal("plaintext option ignored"); return nil }}
		newHandler(svc, "", newConsoleManager()).ServeHTTP(resp, req)
		want := http.StatusBadRequest
		if strings.Contains(query, "to_disk=true") {
			want = http.StatusNotImplemented
		}
		if resp.Code != want {
			t.Fatalf("query=%s status=%d body=%s", query, resp.Code, resp.Body)
		}
	}
}
