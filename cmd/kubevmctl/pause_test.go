package main

import (
	"reflect"
	"testing"

	"kube-vm/control"
)

func TestPauseFlagsPayload(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	for _, tc := range []struct {
		args                  []string
		toDisk, wakeOnNetwork bool
	}{
		{[]string{"vm"}, false, false},
		{[]string{"vm", "--to-disk"}, true, false},
		{[]string{"vm", "--wake-on-network"}, false, true},
		{[]string{"vm", "--to-disk", "--wake-on-network"}, true, true},
		{[]string{"vm", "--to-disk=false", "--wake-on-network=false"}, false, false},
	} {
		calls := 0
		controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
			if action == "list" {
				return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
			}
			calls++
			want := map[string]any{"uid": "vm", "to_disk": tc.toDisk, "wake_on_network": tc.wakeOnNetwork}
			if action != "pause" || !reflect.DeepEqual(payload, want) {
				t.Errorf("action=%s payload=%#v want=%#v", action, payload, want)
			}
			return control.Response{OK: true, UID: "vm"}, nil
		}
		cmd := newPauseCmd()
		cmd.SetArgs(tc.args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("calls=%d", calls)
		}
	}
}
