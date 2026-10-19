package control

import (
	"errors"
	"strings"
	"testing"
)

type pauseHandlerStub struct {
	Handler
	calls int
	uid   string
	opts  PauseOptions
	err   error
}

func (h *pauseHandlerStub) Status(string) string { return "paused" }
func (h *pauseHandlerStub) Pause(uid string) error {
	h.calls++
	h.uid = uid
	return h.err
}
func (h *pauseHandlerStub) PauseWithOptions(uid string, opts PauseOptions) error {
	h.opts = opts
	return h.Pause(uid)
}

func TestPauseRequestOptions(t *testing.T) {
	for _, opts := range []PauseOptions{{}, {ToDisk: true}, {WakeOnNetwork: true}, {ToDisk: true, WakeOnNetwork: true}} {
		h := &pauseHandlerStub{}
		resp := handleRequest(Request{Action: "pause", Payload: map[string]any{
			"uid": "vm", "to_disk": opts.ToDisk, "wake_on_network": opts.WakeOnNetwork,
		}}, h)
		if !resp.OK || h.calls != 1 || h.uid != "vm" || h.opts != opts {
			t.Fatalf("options=%+v response=%+v handler=%+v", opts, resp, h)
		}
	}
	h := &pauseHandlerStub{}
	if resp := handleRequest(Request{Action: "pause"}, h); !resp.OK || h.opts != (PauseOptions{}) {
		t.Fatalf("omitted options: %+v %+v", resp, h)
	}
	h.err = errors.New("pause failed")
	if resp := handleRequest(Request{Action: "pause"}, h); resp.OK || resp.Error != h.err.Error() {
		t.Fatalf("pause error lost: %+v", resp)
	}
}

func TestPauseRequestRejectsNonBooleanOptions(t *testing.T) {
	for _, key := range []string{"to_disk", "wake_on_network"} {
		for _, value := range []any{"true", "false", 1, nil, []any{}, map[string]any{}} {
			h := &pauseHandlerStub{}
			resp := handleRequest(Request{Action: "pause", Payload: map[string]any{key: value}}, h)
			if resp.OK || !strings.Contains(resp.Error, key+" must be a boolean") || h.calls != 0 {
				t.Fatalf("%s=%#v: %+v calls=%d", key, value, resp, h.calls)
			}
		}
	}
}

type legacyPauseHandler struct{ Handler }

func (legacyPauseHandler) Status(string) string { return "paused" }
func (legacyPauseHandler) Pause(string) error   { return nil }

func TestPauseLegacyHandler(t *testing.T) {
	h := legacyPauseHandler{}
	if resp := handleRequest(Request{Action: "pause"}, h); !resp.OK {
		t.Fatal(resp)
	}
	if resp := handleRequest(Request{Action: "pause", Payload: map[string]any{"to_disk": true}}, h); resp.OK {
		t.Fatal("legacy handler silently ignored disk option")
	}
}
