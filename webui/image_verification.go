package webui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

var ErrImageVerificationBusy = errors.New("image verification busy; try again after the current verification finishes")

// ImagePolicy exposes operator policy without keys or writable settings.
type ImagePolicy struct {
	Required       bool  `json:"required"`
	TrustedKeys    int   `json:"trusted_keys"`
	MaxBytes       int64 `json:"max_bytes"`
	AllowSnapshots bool  `json:"allow_unsigned_snapshots"`
}

type ImageVerification struct {
	Verified bool   `json:"verified"`
	SHA256   string `json:"sha256"`
	Length   int64  `json:"length"`
}

func imagePolicyHandler(svc Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		if svc.ImagePolicy == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "image policy unavailable"})
			return
		}
		policy, err := svc.ImagePolicy()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": policy})
	}
}

func verifyBaseDiskHandler(svc Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		if svc.VerifyBaseDisk == nil || svc.BaseDisks == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "image verification unavailable"})
			return
		}
		var request struct {
			Disk string `json:"disk"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil || request.Disk == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid verification request"})
			return
		}
		if decoder.Decode(new(any)) != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid verification request"})
			return
		}
		known := false
		for _, disk := range svc.BaseDisks() {
			if disk == request.Disk {
				known = true
				break
			}
		}
		if !known {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "unknown base disk"})
			return
		}
		result, err := svc.VerifyBaseDisk(request.Disk)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrImageVerificationBusy) {
				status = http.StatusConflict
			}
			writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if !result.Verified {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "image was not verified by a trusted signer"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "disk": request.Disk, "verification": result})
	}
}
