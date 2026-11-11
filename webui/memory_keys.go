package webui

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"kube-vm/pkg/memorycrypt"
)

func registerMemoryKeys(mux *http.ServeMux, token string, api func(http.HandlerFunc) http.HandlerFunc) {
	// Set no-store outside the auth wrapper, including on rejected requests.
	mux.HandleFunc("/api/v1/memory-keys", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if strings.TrimSpace(token) == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "memory-key management requires a configured web token"})
			return
		}
		api(func(w http.ResponseWriter, r *http.Request) {
			// Explicit check also prevents any general API authentication bypass.
			if !authorized(r, token) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			handleMemoryKeys(w, r)
		})(w, r)
	})
}

func handleMemoryKeys(w http.ResponseWriter, r *http.Request) {
	operation := "status"
	payload := map[string]any{}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var request struct {
			Operation string  `json:"operation"`
			Key       *string `json:"key,omitempty"`
			ID        *string `json:"id,omitempty"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid memory-key JSON request (maximum 4096 bytes)"})
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected exactly one JSON object"})
			return
		}
		operation = request.Operation
		valid := false
		switch operation {
		case "generate":
			valid = request.Key == nil && request.ID == nil
		case "import":
			if r.TLS == nil {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "key import requires TLS (HTTPS), including on loopback"})
				return
			}
			if request.Key != nil && request.ID == nil {
				key, err := base64.StdEncoding.Strict().DecodeString(*request.Key)
				valid = err == nil && len(key) == 32
				clear(key)
				if valid {
					payload["key"] = *request.Key
				}
			}
		case "activate":
			valid = request.Key == nil && request.ID != nil && strings.TrimSpace(*request.ID) != ""
			if valid {
				payload["id"] = *request.ID
			}
		}
		if !valid {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected generate, import with a base64-encoded 32-byte key, or activate with an id; no extra fields"})
			return
		}
		defer delete(payload, "key")
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	status, err := memorycrypt.Default.Manage(operation, payload)
	if err != nil {
		// Do not reflect manager errors that might contain user-supplied secrets.
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "memory-key operation failed; check daemon key-directory configuration and key ID"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "memory_keys": status})
}
