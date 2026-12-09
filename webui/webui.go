package webui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
	"kube-vm/control"
	"kube-vm/pkg/agentic"
	"kube-vm/pkg/automation"
	"kube-vm/pkg/guestlog"
	"kube-vm/switchclient"
	"kube-vm/vmconfig"
)

// Service provides the VM operations used by the web UI.
type Service struct {
	Automations        *automation.Manager
	Agentic            *agentic.Manager
	TLSCert, TLSKey    string
	BuilderSocket      string
	SwitchEnabled      bool
	ListSwitchPorts    func(context.Context) ([]switchclient.Port, error)
	SetSwitchPort      func(ctx context.Context, uid string, nicIndex int, connected bool, guestMAC string) error
	Start              func(uid string, payload map[string]any) (string, error)
	Stop               func(uid string) error
	Delete             func(uid string) error
	Pause              func(uid string) error
	PauseWithOptions   func(uid string, options control.PauseOptions) error
	Resume             func(uid string) error
	SetActivityTimeout func(uid string, timeout time.Duration) error
	SetActivityOptions func(uid string, options control.ActivityOptions) error
	// ResizeDisk grows a VM's writable CoW disk; disk -1 selects the only one.
	ResizeDisk          func(uid string, disk int, size int64) (control.DiskResizeResult, error)
	Save                func(uid, path string) error
	Restore             func(uid, path string) error
	SaveWithOptions     func(uid, path string, opts control.SnapshotOptions) error
	RestoreWithOptions  func(uid, path string, opts control.SnapshotOptions) error
	CheckVM             func(uid string) error
	ListVMs             func() any
	DaemonStats         func() any
	DefaultStartPayload func() map[string]any
	GlobalConfigs       func() []map[string]any
	BaseDisks           func() []string
	BaseDisksWithError  func() ([]string, error)
	BootArtifacts       func() (vmconfig.BootArtifacts, error)
	SaveConfig          func(item map[string]any) (map[string]any, error)
	PromoteConfig       func(id string) (map[string]any, error)
	DeleteConfig        func(id string) error
	ConsoleSocket       func(uid string) (string, error)
	GuestIP             func(uid string) (string, error)
	// InitLogs returns kube-vm-init records received over vsock after a cursor.
	InitLogs func(uid string, after uint64) (guestlog.Snapshot, error)
}

// Serve runs the web frontend and API on addr.
// If token is non-empty, API and console endpoints require bearer auth.
func Serve(ctx context.Context, addr string, svc Service, token string) error {
	tlsConfig, err := sharedconfig.ServerTLS(svc.TLSCert, svc.TLSKey)
	if err != nil {
		return err
	}
	mgr := newConsoleManager()
	httpServer := &http.Server{Addr: addr, Handler: newHandler(svc, token, mgr), TLSConfig: tlsConfig, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		mgr.closeAll()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	if tlsConfig != nil {
		err = httpServer.ListenAndServeTLS("", "")
	} else {
		err = httpServer.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func switchRequested(payload map[string]any) bool {
	if selected, _ := payload["switch"].(bool); selected {
		return true
	}
	if nics, ok := payload["nics"].([]any); ok {
		for _, raw := range nics {
			if nic, ok := raw.(map[string]any); ok && nic["switch"] == true {
				return true
			}
		}
	}
	return false
}

// parsePersistenceRequest bounds bodies and rejects duplicate fields, including
// collisions between JSON, form and query parameters. Boolean strings are only
// accepted in form/query input, and only as literal true or false.
func parsePersistenceRequest(w http.ResponseWriter, r *http.Request, boolKeys ...string) (map[string]any, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	payload := make(map[string]any)
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		decoder := json.NewDecoder(r.Body)
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return nil, errors.New("expected a JSON object")
		}
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := token.(string)
			if !ok {
				return nil, errors.New("expected a JSON field name")
			}
			if _, present := payload[key]; present {
				return nil, fmt.Errorf("%s must be specified once", key)
			}
			var value any
			if err := decoder.Decode(&value); err != nil {
				return nil, err
			}
			payload[key] = value
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return nil, errors.New("expected exactly one JSON object")
		}
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	// ParseForm does not consume bodies with an unrecognized content type.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, err
	}
	for _, key := range append([]string{"uid", "path"}, boolKeys...) {
		if values, present := r.Form[key]; present {
			if _, inJSON := payload[key]; inJSON || len(values) != 1 {
				return nil, fmt.Errorf("%s must be specified once", key)
			}
			if key == "uid" || key == "path" {
				payload[key] = values[0]
			} else {
				switch values[0] {
				case "true":
					payload[key] = true
				case "false":
					payload[key] = false
				default:
					return nil, fmt.Errorf("%s must be true or false", key)
				}
			}
		}
	}
	for _, key := range []string{"uid", "path"} {
		if value, present := payload[key]; present {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%s must be a string", key)
			}
			payload[key] = strings.TrimSpace(text)
		}
	}
	return payload, nil
}

func newHandler(svc Service, token string, mgr *consoleManager) http.Handler {
	mux := http.NewServeMux()
	ports := newPortSessions(svc.GuestIP)
	mux.Handle("/vm-port/", ports)
	mux.Handle("/api/v1/builder/", builderHandler(svc.BuilderSocket, token))
	builderUI := builderUIHandler(svc.BuilderSocket, token)
	mux.Handle("/builder", builderUI)
	mux.Handle("/builder/", builderUI)
	mux.Handle("/assets/", uiAssetHandler())
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		page, err := renderIndex(builderEnabled(svc.BuilderSocket, token), svc.SwitchEnabled && token != "", token != "")
		if err != nil {
			http.Error(w, "web UI unavailable", http.StatusInternalServerError)
			return
		}
		setUIHeaders(w, "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("/console", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/console" {
			http.NotFound(w, r)
			return
		}
		page, err := staticAsset("console.html")
		if err != nil {
			http.Error(w, "web UI unavailable", http.StatusInternalServerError)
			return
		}
		setUIHeaders(w, "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})

	api := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rv := recover(); rv != nil {
					slog.Error("Web API handler panic", "path", r.URL.Path, "method", r.Method, "panic", rv, "stack", string(debug.Stack()))
					writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "internal server error"})
				}

			}()
			if token != "" && !authorized(r, token) && !consoleReadOnlyPollRequest(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			h(w, r)
		}
	}

	mux.HandleFunc("/api/v1/vms/port", api(ports.manage))
	registerMemoryKeys(mux, token, api)
	registerAutomations(mux, svc.Automations, token, api)
	registerAgentic(mux, svc.Agentic, token, api)
	mux.HandleFunc("/api/v1/switch/ports", api(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if token == "" || !svc.SwitchEnabled {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "switch management requires a configured switch socket and web token"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			if svc.ListSwitchPorts == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "switch listing is unavailable"})
				return
			}
			items, err := svc.ListSwitchPorts(r.Context())
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ports": items})
		case http.MethodPost, http.MethodDelete:
			if svc.SetSwitchPort == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "switch management is unavailable"})
				return
			}
			var request struct {
				UID      string `json:"uid"`
				NICIndex *int   `json:"nic_index"`
				GuestMAC string `json:"guest_mac,omitempty"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&request); err != nil || request.UID == "" || request.NICIndex == nil || *request.NICIndex < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected VM uid and nonnegative nic_index"})
				return
			}
			if err := decoder.Decode(new(any)); err != io.EOF {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected exactly one JSON object"})
				return
			}
			if err := svc.SetSwitchPort(r.Context(), request.UID, *request.NICIndex, r.Method == http.MethodPost, request.GuestMAC); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			w.Header().Set("Allow", "GET, POST, DELETE")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		}
	}))
	mux.HandleFunc("/api/v1/vms", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"daemon": svc.DaemonStats(),
			"vms":    svc.ListVMs(),
		})
	}))

	mux.HandleFunc("/api/v1/vms/activity-timeout", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		var request struct {
			UID           string          `json:"uid"`
			Timeout       *string         `json:"activity_timeout"`
			DiskTimeout   json.RawMessage `json:"activity_disk_timeout"`
			WakeOnNetwork json.RawMessage `json:"wake_on_network"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil || strings.TrimSpace(request.UID) == "" || request.Timeout == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected VM uid and activity_timeout duration string"})
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected exactly one JSON object"})
			return
		}
		payload := map[string]any{"activity_timeout": *request.Timeout}
		for key, raw := range map[string]json.RawMessage{"activity_disk_timeout": request.DiskTimeout, "wake_on_network": request.WakeOnNetwork} {
			if len(raw) != 0 {
				var value any
				if err := json.Unmarshal(raw, &value); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				payload[key] = value
			}
		}
		options, err := control.ParseActivityOptions(payload)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if svc.SetActivityOptions != nil {
			err = svc.SetActivityOptions(request.UID, options)
		} else if svc.SetActivityTimeout != nil && request.DiskTimeout == nil && request.WakeOnNetwork == nil {
			err = svc.SetActivityTimeout(request.UID, options.Timeout)
		} else {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "activity timeout is not available"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "activity_timeout": options.Timeout.String(),
			"activity_disk_timeout": options.DiskTimeout.String(), "wake_on_network": options.WakeOnNetwork})
	}))

	mux.HandleFunc("/api/v1/vms/disk-resize", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		var request struct {
			UID  string `json:"uid"`
			Disk any    `json:"disk"`
			Size any    `json:"size"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil || strings.TrimSpace(request.UID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected VM uid, size and optional disk index"})
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expected exactly one JSON object"})
			return
		}
		disk, size, err := control.ParseDiskResizeOptions(map[string]any{"disk": request.Disk, "size": request.Size})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if svc.ResizeDisk == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "disk resizing is not available"})
			return
		}
		result, err := svc.ResizeDisk(strings.TrimSpace(request.UID), disk, size)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": result.UID, "disk_resize": result})
	}))

	mux.HandleFunc("/api/v1/boot/artifacts", api(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		if svc.BootArtifacts == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "boot artifact discovery unavailable"})
			return
		}
		artifacts, err := svc.BootArtifacts()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": fmt.Sprintf("list boot artifacts: %v", err)})
			return
		}
		writeJSON(w, http.StatusOK, struct {
			OK bool `json:"ok"`
			vmconfig.BootArtifacts
		}{true, artifacts})
	}))

	mux.HandleFunc("/api/v1/disks/base", api(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		disks := []string{}
		if svc.BaseDisksWithError != nil {
			var err error
			disks, err = svc.BaseDisksWithError()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": fmt.Sprintf("list base disks: %v", err)})
				return
			}
		} else if svc.BaseDisks != nil {
			disks = svc.BaseDisks()
		}
		if disks == nil {
			disks = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "disks": disks})
	}))

	mux.HandleFunc("/api/v1/configs/global", api(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			configs := []map[string]any{}
			if svc.GlobalConfigs != nil {
				configs = svc.GlobalConfigs()
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "configs": configs})
			return
		case http.MethodPost:
			if svc.SaveConfig == nil {
				writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "config saving is not available"})
				return
			}
			var item map[string]any
			if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
				if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON config"})
					return
				}
			} else {
				if err := r.ParseForm(); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid form config"})
					return
				}
				item = map[string]any{}
				for key, values := range r.Form {
					if len(values) == 0 {
						continue
					}
					item[key] = values[0]
				}
			}
			if item == nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing config payload"})
				return
			}
			if payload, ok := item["payload"].(map[string]any); ok {
				if _, err := vmconfig.AutoCOWEnabled(payload); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				if _, _, err := control.ParseMemoryOptions(payload); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
			}
			cfg, err := svc.SaveConfig(item)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg})
			return
		case http.MethodDelete:
			if svc.DeleteConfig == nil {
				writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "config deletion is not available"})
				return
			}
			id := strings.TrimSpace(r.URL.Query().Get("id"))
			if id == "" {
				_ = r.ParseForm()
				id = strings.TrimSpace(r.FormValue("id"))
			}
			if id == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
				return
			}
			if err := svc.DeleteConfig(id); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
			return
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		}
	}))

	mux.HandleFunc("/api/v1/configs/promote", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		if svc.PromoteConfig == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "config promotion is not available"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var item struct {
			ID string `json:"id"`
		}
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&item); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON config promotion"})
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON config promotion"})
			return
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
			return
		}
		cfg, err := svc.PromoteConfig(id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg})
	}))

	mux.HandleFunc("/api/v1/vms/start", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		uid, payload, err := parseStartRequest(r)
		if err != nil {
			slog.Warn("Web start request rejected: invalid body", "remote", r.RemoteAddr, "content_type", r.Header.Get("Content-Type"), "error", err)
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if uid == "" && len(payload) == 0 && svc.DefaultStartPayload != nil {
			payload = svc.DefaultStartPayload()
		}
		if _, _, err := control.ParseMemoryOptions(payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if (!svc.SwitchEnabled || token == "") && switchRequested(payload) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "switch registration requires a configured switch socket and web token"})
			return
		}
		slog.Debug("Web start request received", "remote", r.RemoteAddr, "vm", uid)
		started, err := svc.Start(uid, payload)
		if err != nil {
			slog.Warn("Web start request failed", "remote", r.RemoteAddr, "vm", uid, "error", err)
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": started})
	}))

	mux.HandleFunc("/api/v1/vms/delete", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.Header().Set("Allow", "DELETE")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		uid := strings.TrimSpace(r.URL.Query().Get("uid"))
		if uid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
			return
		}
		if svc.Delete == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "VM deletion is not available"})
			return
		}
		if err := svc.Delete(uid); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid})
	}))

	mux.HandleFunc("/api/v1/vms/init-logs", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		uid := strings.TrimSpace(r.URL.Query().Get("uid"))
		if uid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
			return
		}
		var after uint64
		if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
			parsed, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "after must be a non-negative integer"})
				return
			}
			after = parsed
		}
		if svc.InitLogs == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "guest init logs are not available"})
			return
		}
		logs, err := svc.InitLogs(uid, after)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "init_logs": logs})
	}))

	mux.HandleFunc("/api/v1/vms/stop", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		uid := strings.TrimSpace(r.URL.Query().Get("uid"))
		if uid == "" {
			_ = r.ParseForm()
			uid = strings.TrimSpace(r.FormValue("uid"))
		}
		if uid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
			return
		}
		if err := svc.Stop(uid); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid})
	}))

	mux.HandleFunc("/api/v1/vms/pause", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		payload, err := parsePersistenceRequest(w, r, "to_disk", "wake_on_network", "no_encryption")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		options, err := control.ParsePauseOptions(payload)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		uid, _ := payload["uid"].(string)
		if uid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
			return
		}
		if svc.PauseWithOptions == nil && (svc.Pause == nil || options.ToDisk || options.WakeOnNetwork || options.NoEncryption) {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "pause not implemented"})
			return
		}
		if svc.PauseWithOptions != nil {
			err = svc.PauseWithOptions(uid, options)
		} else {
			err = svc.Pause(uid)
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid})
	}))

	mux.HandleFunc("/api/v1/vms/resume", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		uid := strings.TrimSpace(r.URL.Query().Get("uid"))
		if uid == "" {
			_ = r.ParseForm()
			uid = strings.TrimSpace(r.FormValue("uid"))
		}
		if uid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
			return
		}
		if svc.Resume == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "resume not implemented"})
			return
		}
		if err := svc.Resume(uid); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid})
	}))

	for _, action := range []string{"save", "restore"} {
		legacy, withOptions := svc.Save, svc.SaveWithOptions
		if action == "restore" {
			legacy, withOptions = svc.Restore, svc.RestoreWithOptions
		}
		mux.HandleFunc("/api/v1/vms/"+action, api(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
				return
			}
			payload, err := parsePersistenceRequest(w, r, "no_encryption")
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			uid, _ := payload["uid"].(string)
			path, _ := payload["path"].(string)
			if uid == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
				return
			}
			if path == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "path is required"})
				return
			}
			options, err := control.ParseSnapshotOptions(payload)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if withOptions == nil && (legacy == nil || options.NoEncryption) {
				writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": action + " options not implemented"})
				return
			}
			if withOptions != nil {
				err = withOptions(uid, path, options)
			} else {
				err = legacy(uid, path)
			}
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "path": path})
		}))
	}

	mux.HandleFunc("/api/v1/stats", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "daemon": svc.DaemonStats()})
	}))

	mux.HandleFunc("/api/v1/console/open", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		uid := strings.TrimSpace(r.URL.Query().Get("uid"))
		if uid == "" {
			_ = r.ParseForm()
			uid = strings.TrimSpace(r.FormValue("uid"))
		}
		if uid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid is required"})
			return
		}
		if svc.CheckVM != nil {
			if err := svc.CheckVM(uid); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
		}
		sock, err := svc.ConsoleSocket(uid)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		conn, err := net.DialTimeout("unix", sock, 2*time.Second)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		sid := randID()
		mgr.add(sid, uid, conn)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session_id": sid, "uid": uid})
	}))

	mux.HandleFunc("/api/v1/console/poll", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		sid := strings.TrimSpace(r.URL.Query().Get("id"))
		if sid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
			return
		}
		offset := int64(0)
		if rawOffset := strings.TrimSpace(r.URL.Query().Get("offset")); rawOffset != "" {
			parsedOffset, err := strconv.ParseInt(rawOffset, 10, 64)
			if err != nil || parsedOffset < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "offset must be a non-negative integer"})
				return
			}
			offset = parsedOffset
		}
		s := mgr.get(sid)
		if s == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "console session not found"})
			return
		}
		chunk, closed, nextOffset := s.poll(offset)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"closed":   closed,
			"data_b64": base64.StdEncoding.EncodeToString(chunk),
			"offset":   nextOffset,
		})
	}))

	mux.HandleFunc("/api/v1/console/input", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		sid := strings.TrimSpace(r.URL.Query().Get("id"))
		if sid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
			return
		}
		s := mgr.get(sid)
		if s == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "console session not found"})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 8192))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := s.write(body); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("/api/v1/console/close", api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			return
		}
		sid := strings.TrimSpace(r.URL.Query().Get("id"))
		if sid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
			return
		}
		mgr.remove(sid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	return mux
}
