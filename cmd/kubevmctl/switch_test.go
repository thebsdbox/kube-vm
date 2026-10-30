package main

import (
	"strings"
	"testing"

	"kube-vm/control"
)

func TestStartSwitchOption(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	calls := 0
	controlDial = func(socket, action string, payload map[string]any) (control.Response, error) {
		if action != "start" || payload["tap"] != "tap0" || payload["mac"] != "02:00:00:00:00:01" || payload["switch"] != true {
			t.Errorf("unexpected start request: %s %+v", action, payload)
		}
		calls++
		return control.Response{OK: true, UID: "guest"}, nil
	}
	cmd := newRootCmd()
	cmd.SetArgs([]string{"start", "--detach", "--tap", "tap0", "--mac", "02:00:00:00:00:01", "--switch"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("start called %d times", calls)
	}
	for _, args := range [][]string{
		{"start", "--detach", "--switch"},
		{"start", "--detach", "--switch", "--tap", "tap0"},
		{"start", "--detach", "--switch", "--nat", "--mac", "02:00:00:00:00:01"},
	} {
		cmd = newRootCmd()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--switch requires") {
			t.Fatalf("invalid option %v: %v", args, err)
		}
	}
	if calls != 1 {
		t.Fatalf("invalid starts dialed daemon %d times", calls)
	}
}
