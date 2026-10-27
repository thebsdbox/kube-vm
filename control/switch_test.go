package control

import (
	"errors"
	"strings"
	"testing"

	"kube-vm/switchclient"
)

type switchHandlerStub struct {
	Handler
	calls int
	err   error
}

func (h *switchHandlerStub) RegisterSwitch(uid, mac string) (switchclient.Port, error) {
	h.calls++
	if uid != "guest" || mac != "02:00:00:00:01:23" {
		return switchclient.Port{}, errors.New("unexpected registration")
	}
	return switchclient.Port{ID: uid + ".eth0", Interface: "tap0", MAC: mac, IfIndex: 7}, h.err
}

func TestSwitchRegistrationRequest(t *testing.T) {
	h := &switchHandlerStub{}
	for _, payload := range []map[string]any{nil, {"uid": "guest"}, {"uid": "guest", "mac": 7}} {
		if resp := handleRequest(Request{Action: "switch-register", Payload: payload}, h); resp.OK || h.calls != 0 {
			t.Fatalf("invalid request: %+v calls=%d", resp, h.calls)
		}
	}
	req := Request{Action: "switch-register", Payload: map[string]any{"uid": "guest", "mac": "02:00:00:00:01:23"}}
	if resp := handleRequest(req, h); !resp.OK || resp.Port == nil || resp.Port.IfIndex != 7 || h.calls != 1 {
		t.Fatalf("registration: %+v calls=%d", resp, h.calls)
	}
	h.err = errors.New("switch unavailable")
	if resp := handleRequest(req, h); resp.OK || !strings.Contains(resp.Error, "switch unavailable") {
		t.Fatalf("failed registration: %+v", resp)
	}
	if resp := handleRequest(req, legacyPauseHandler{}); resp.OK {
		t.Fatalf("unsupported handler accepted registration: %+v", resp)
	}
}
