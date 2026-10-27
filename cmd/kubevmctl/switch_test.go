package main

import (
	"bytes"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/switchclient"
)

func TestSwitchRegisterCommand(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	calls := 0
	controlDial = func(socket, action string, payload map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "guest"}}}, nil
		}
		calls++
		if action != "switch-register" || payload["uid"] != "guest" || payload["mac"] != "02:00:00:00:01:23" {
			t.Errorf("unexpected control request: %s %+v", action, payload)
		}
		return control.Response{OK: true, Port: &switchclient.Port{ID: "guest.eth0", Interface: "tap0", MAC: "02:00:00:00:01:23", IfIndex: 7}}, nil
	}
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"switch-register", "guest", "--mac", "02:00:00:00:01:23"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !strings.Contains(out.String(), "id=guest.eth0 interface=tap0") {
		t.Fatalf("unexpected result: calls=%d output=%q", calls, out.String())
	}
	cmd = newRootCmd()
	cmd.SetArgs([]string{"switch-register", "guest"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--mac is required") || calls != 1 {
		t.Fatalf("missing MAC: %v, calls=%d", err, calls)
	}
}
