package webui

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"kube-vm/control"
	"kube-vm/pkg/diskimage"
	"kube-vm/pkg/guestconfig"
	"kube-vm/vmconfig"
)

func parseStartRequest(r *http.Request) (string, map[string]any, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, 24<<20)
	payload := map[string]any{}
	uid := ""

	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var raw map[string]any
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&raw); err != nil {
			return "", nil, fmt.Errorf("invalid JSON payload: %w", err)
		}
		if raw == nil || decoder.Decode(new(any)) != io.EOF {
			return "", nil, fmt.Errorf("start payload must be one JSON object")
		}
		if v, ok := raw["uid"].(string); ok {
			uid = strings.TrimSpace(v)
		}
		for k, v := range raw {
			if k == "uid" {
				continue
			}
			payload[k] = v
		}
		cowFields := make(map[string]string, 2)
		for _, key := range []string{"cow_base", "cow_overlay"} {
			if value, present := raw[key]; present {
				text, ok := value.(string)
				if !ok {
					return "", nil, fmt.Errorf("%s must be a string", key)
				}
				cowFields[key] = strings.TrimSpace(text)
			}
		}
		if err := appendCOWBlockPayload(payload, cowFields["cow_base"], cowFields["cow_overlay"]); err != nil {
			return "", nil, err
		}
		if _, err := diskimage.ParseEntries(payload["provision"]); err != nil {
			return "", nil, err
		}
		if access, present := payload["ssh_access"]; present && access == nil {
			return "", nil, fmt.Errorf("ssh_access must be an object")
		}
		if _, err := diskimage.ParseSSHAccess(payload["ssh_access"]); err != nil {
			return "", nil, err
		}
		if _, err := guestconfig.FromPayload(payload["guest_config"]); err != nil {
			return "", nil, err
		}
		if _, err := control.ParseSnapshotOptions(payload); err != nil {
			return "", nil, err
		}
		return uid, payload, nil
	}

	if err := r.ParseForm(); err != nil {
		return "", nil, fmt.Errorf("invalid form payload: %w", err)
	}
	uid = strings.TrimSpace(r.FormValue("uid"))
	copyFormValue(payload, r, "kernel")
	copyFormValue(payload, r, "uki")
	copyFormValue(payload, r, "initrd")
	copyFormValue(payload, r, "firmware")
	copyFormValue(payload, r, "iso")
	copyFormValue(payload, r, "cmdline")
	copyFormValue(payload, r, "serial_console")
	copyFormValue(payload, r, "tap")
	copyFormValue(payload, r, "nat")
	copyFormValue(payload, r, "vhost")
	copyFormValue(payload, r, "snapshot")
	if values, present := r.Form["no_encryption"]; present {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
			return "", nil, fmt.Errorf("no_encryption must be true or false and specified once")
		}
		payload["no_encryption"] = values[0] == "true"
	}
	copyFormValue(payload, r, "mem")
	if values, present := r.Form["memory_balancing"]; present {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false" && values[0] != "on") {
			return "", nil, fmt.Errorf("memory_balancing must be a boolean")
		}
		payload["memory_balancing"] = values[0] != "false"
	}
	if values, present := r.Form["nested_virtualization"]; present {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false" && values[0] != "on") {
			return "", nil, fmt.Errorf("nested_virtualization must be a boolean")
		}
		payload["nested_virtualization"] = values[0] != "false"
	}
	if raw := strings.TrimSpace(r.FormValue("memory_min")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || len(r.Form["memory_min"]) != 1 {
			return "", nil, fmt.Errorf("memory_min must be an integer MiB value")
		}
		payload["memory_min"] = value
	}
	copyFormValue(payload, r, "cpu")
	copyFormValue(payload, r, "activity_timeout")
	copyFormValue(payload, r, "activity_disk_timeout")
	if values, present := r.Form["wake_on_network"]; present {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
			return "", nil, fmt.Errorf("wake_on_network must be true or false")
		}
		payload["wake_on_network"] = values[0] == "true"
	}
	copyFormValue(payload, r, "base_disk")
	copyFormValue(payload, r, "disk_size")
	if values, present := r.Form["auto_cow"]; present {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false" && values[0] != "on") {
			return "", nil, fmt.Errorf("auto_cow must be a boolean")
		}
		payload["auto_cow"] = values[0] != "false"
	}

	blocks := splitBlockSpecs(strings.TrimSpace(r.FormValue("block")))
	if len(blocks) > 0 {
		payload["block"] = blocks
	}
	if err := appendCOWBlockPayload(payload, strings.TrimSpace(r.FormValue("cow_base")), strings.TrimSpace(r.FormValue("cow_overlay"))); err != nil {
		return "", nil, err
	}
	if values, ok := r.Form["provision"]; ok {
		if len(values) != 1 {
			return "", nil, fmt.Errorf("provision must be one JSON array")
		}
		var provision any
		if err := json.Unmarshal([]byte(values[0]), &provision); err != nil {
			return "", nil, fmt.Errorf("provision must be a valid JSON array")
		}
		if _, err := diskimage.ParseEntries(provision); err != nil {
			return "", nil, err
		}
		payload["provision"] = provision
	}
	if values, ok := r.Form["ssh_access"]; ok {
		if len(values) != 1 {
			return "", nil, fmt.Errorf("ssh_access must be one JSON object")
		}
		var access any
		if err := json.Unmarshal([]byte(values[0]), &access); err != nil {
			return "", nil, fmt.Errorf("ssh_access must be a valid JSON object")
		}
		if access == nil {
			return "", nil, fmt.Errorf("ssh_access must be an object")
		}
		if _, err := diskimage.ParseSSHAccess(access); err != nil {
			return "", nil, err
		}
		payload["ssh_access"] = access
	}
	if values, ok := r.Form["guest_config"]; ok {
		if len(values) != 1 {
			return "", nil, fmt.Errorf("guest_config must be one JSON object")
		}
		if _, err := guestconfig.FromPayload(values[0]); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(values[0]) != "" {
			payload["guest_config"] = values[0]
		}
	}
	return uid, payload, nil
}

func copyFormValue(payload map[string]any, r *http.Request, key string) {
	if val := strings.TrimSpace(r.FormValue(key)); val != "" {
		payload[key] = val
	}
}

func appendCOWBlockPayload(payload map[string]any, cowBase, cowOverlay string) error {
	// Retain the custom base during validation even for HTML form requests.
	if cowBase != "" {
		payload["cow_base"] = cowBase
	}
	autoCOW, err := vmconfig.AutoCOWEnabled(payload)
	if err != nil {
		return err
	}
	blocks := coerceStringSlice(payload["block"])
	if autoCOW && cowBase != "" && cowOverlay == "" {
		blocks = append(blocks, cowBase)
	} else {
		if err := appendCOWBlockSpec(&blocks, cowBase, cowOverlay); err != nil {
			return err
		}
	}
	if len(blocks) > 0 {
		payload["block"] = blocks
	}
	delete(payload, "cow_base")
	delete(payload, "cow_overlay")
	return nil
}

func normalizeBaseDiskPayload(payload map[string]any) {
	if payload == nil {
		return
	}
	if v, ok := payload["base_disk"]; ok {
		if s, ok := v.(string); ok {
			payload["base_disk"] = strings.TrimSpace(s)
		}
	}
}

func appendCOWBlockSpec(blocks *[]string, cowBase, cowOverlay string) error {
	if cowBase == "" && cowOverlay == "" {
		return nil
	}
	if cowBase == "" || cowOverlay == "" {
		return fmt.Errorf("cow base and cow overlay must both be set")
	}
	spec, err := vmconfig.EncodeCOWBlockSpec(cowBase, cowOverlay)
	if err != nil {
		return err
	}
	*blocks = append(*blocks, spec)
	return nil
}

func splitBlockSpecs(blocksRaw string) []string {
	if strings.TrimSpace(blocksRaw) == "" {
		return nil
	}
	parts := strings.FieldsFunc(blocksRaw, func(r rune) bool {
		return r == '\n' || r == ','
	})
	blocks := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			blocks = append(blocks, p)
		}
	}
	return blocks
}

func coerceStringSlice(v any) []string {
	appendSplit := func(out []string, raw string) []string {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' }) {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
		return out
	}

	switch val := v.(type) {
	case nil:
		return nil
	case []string:
		out := make([]string, 0, len(val))
		for _, s := range val {
			out = appendSplit(out, s)
		}
		return out
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			out = appendSplit(out, strings.TrimSpace(asJSONString(item)))
		}
		return out
	case string:
		return splitBlockSpecs(val)
	default:
		s := strings.TrimSpace(asJSONString(v))
		if s == "" {
			return nil
		}
		return appendSplit(nil, s)
	}
}

func asJSONString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func authorized(r *http.Request, token string) bool {
	if token == "" {
		return true
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return true
	}

	for _, candidate := range []string{
		strings.TrimSpace(r.Header.Get("X-Auth-Token")),
		strings.TrimSpace(r.Header.Get("Authorization")),
		strings.TrimSpace(r.URL.Query().Get("token")),
	} {
		if candidate == "" {
			continue
		}
		if candidate == token {
			return true
		}
		if strings.HasPrefix(strings.ToLower(candidate), "bearer ") {
			if strings.TrimSpace(candidate[7:]) == token {
				return true
			}
		}
	}
	return false
}

func consoleReadOnlyPollRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if r.URL.Path != "/api/v1/console/poll" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("console_mode")), "ro")
}

func randID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
