package webui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"kube-vm/pkg/automation"
)

func registerAutomations(mux *http.ServeMux, manager *automation.Manager, token string, api func(http.HandlerFunc) http.HandlerFunc) {
	available := func(w http.ResponseWriter) bool {
		w.Header().Set("Cache-Control", "no-store")
		if manager == nil || token == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "automations require a web token and an available automation store"})
			return false
		}
		return true
	}
	decode := func(w http.ResponseWriter, r *http.Request, value any) error {
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		d.DisallowUnknownFields()
		if err := d.Decode(value); err != nil {
			return err
		}
		if err := d.Decode(new(any)); err != io.EOF {
			return errors.New("expected exactly one JSON object")
		}
		return nil
	}
	replyError := func(w http.ResponseWriter, err error) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	mux.HandleFunc("/api/v1/automations", api(func(w http.ResponseWriter, r *http.Request) {
		if !available(w) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			definitions, runs := manager.List()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "automations": definitions, "runs": runs})
		case http.MethodPost:
			var definition automation.Definition
			if err := decode(w, r, &definition); err != nil {
				replyError(w, err)
				return
			}
			saved, err := manager.Save(definition)
			if err != nil {
				replyError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "automation": saved})
		case http.MethodDelete:
			if err := manager.Delete(r.URL.Query().Get("id")); err != nil {
				replyError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			w.Header().Set("Allow", "GET, POST, DELETE")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		}
	}))
	mux.HandleFunc("/api/v1/automations/runs", api(func(w http.ResponseWriter, r *http.Request) {
		if !available(w) {
			return
		}
		switch r.Method {
		case http.MethodPost:
			var request struct {
				ID string `json:"id"`
			}
			if err := decode(w, r, &request); err != nil {
				replyError(w, err)
				return
			}
			run, err := manager.Start(request.ID)
			if err != nil {
				replyError(w, err)
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "run": run})
		case http.MethodDelete:
			if err := manager.Cancel(r.URL.Query().Get("id")); err != nil {
				replyError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			w.Header().Set("Allow", "POST, DELETE")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		}
	}))
}
