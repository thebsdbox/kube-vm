package control

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParseSnapshotAndPauseEncryptionOptions(t *testing.T) {
	for _, value := range []any{"true", "false", 1, nil, []any{}, map[string]any{}} {
		payload := map[string]any{"to_disk": true, "no_encryption": value}
		if _, err := ParseSnapshotOptions(payload); err == nil || !strings.Contains(err.Error(), "no_encryption must be a boolean") {
			t.Errorf("snapshot accepted %#v: %v", value, err)
		}
		if _, err := ParsePauseOptions(payload); err == nil || !strings.Contains(err.Error(), "no_encryption must be a boolean") {
			t.Errorf("pause accepted %#v: %v", value, err)
		}
	}
	for _, payload := range []map[string]any{nil, {}, {"no_encryption": false}, {"no_encryption": true}} {
		opts, err := ParseSnapshotOptions(payload)
		if err != nil || opts.NoEncryption != (payload["no_encryption"] == true) {
			t.Fatalf("payload=%v opts=%+v err=%v", payload, opts, err)
		}
	}
	if _, err := ParsePauseOptions(map[string]any{"no_encryption": true}); err == nil {
		t.Fatal("plaintext pause without to_disk accepted")
	}
	h := &pauseHandlerStub{}
	resp := handleRequest(Request{Action: "pause", Payload: map[string]any{"uid": "vm", "to_disk": true, "no_encryption": true}}, h)
	if !resp.OK || !h.opts.NoEncryption || !h.opts.ToDisk || h.calls != 1 {
		t.Fatalf("plaintext pause not forwarded: %+v %+v", resp, h)
	}
	for _, opts := range []any{SnapshotOptions{}, PauseOptions{}} {
		data, err := json.Marshal(opts)
		if err != nil || strings.Contains(string(data), "no_encryption") {
			t.Fatalf("default opt-out not omitted: %s %v", data, err)
		}
	}
}

type legacySnapshotHandler struct {
	Handler
	calls int
}

func (*legacySnapshotHandler) Status(string) string { return "paused" }
func (h *legacySnapshotHandler) Save(string, string) error {
	h.calls++
	return nil
}
func (h *legacySnapshotHandler) Restore(string, string) error {
	h.calls++
	return nil
}

type snapshotOptionsHandlerStub struct {
	legacySnapshotHandler
	action, uid, path string
	opts              SnapshotOptions
	err               error
}

func (h *snapshotOptionsHandlerStub) SaveWithOptions(uid, path string, opts SnapshotOptions) error {
	h.action, h.uid, h.path, h.opts = "save", uid, path, opts
	return h.err
}
func (h *snapshotOptionsHandlerStub) RestoreWithOptions(uid, path string, opts SnapshotOptions) error {
	h.action, h.uid, h.path, h.opts = "restore", uid, path, opts
	return h.err
}

func TestSnapshotOptionsDispatch(t *testing.T) {
	for _, action := range []string{"save", "restore"} {
		for _, value := range []any{nil, false, true, "true", 1, []any{}} {
			payload := map[string]any{"uid": "vm", "path": "checkpoint"}
			if value != nil {
				payload["no_encryption"] = value
			}
			req := Request{Action: action, Payload: payload}
			h := &snapshotOptionsHandlerStub{}
			resp := handleRequest(req, h)
			_, isBool := value.(bool)
			valid := value == nil || isBool
			if resp.OK != valid {
				t.Fatalf("%s value=%#v response=%+v", action, value, resp)
			}
			if valid && (h.action != action || h.uid != "vm" || h.path != "checkpoint" || h.opts.NoEncryption != (value == true) || h.calls != 0) {
				t.Fatalf("options handler not preferred: %+v", h)
			}
			if !valid && h.action != "" {
				t.Fatal("invalid option reached handler")
			}
			legacy := &legacySnapshotHandler{}
			resp = handleRequest(req, legacy)
			wantOK := valid && value != true
			if resp.OK != wantOK || (!wantOK && (legacy.calls != 0 || resp.Error == "")) {
				t.Fatalf("legacy %s value=%#v response=%+v calls=%d", action, value, resp, legacy.calls)
			}
		}
		h := &snapshotOptionsHandlerStub{err: errors.New("authentication failed")}
		resp := handleRequest(Request{Action: action, Payload: map[string]any{"path": "checkpoint", "no_encryption": true}}, h)
		if resp.OK || resp.Error != h.err.Error() {
			t.Fatalf("handler error lost: %+v", resp)
		}
	}
}
