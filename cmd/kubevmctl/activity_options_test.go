package main

import (
	"io"
	"testing"

	"kube-vm/control"
)

func TestActivityDiskAndWakeFlags(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	for _, wake := range []string{"true", "false"} {
		wantWake := wake == "true"
		for _, verb := range []string{"start", "activity-timeout"} {
			var got map[string]any
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				if action == "list" {
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
				}
				got = payload
				return control.Response{OK: true, UID: "vm"}, nil
			}
			cmd := newRootCmd()
			cmd.SetOut(io.Discard)
			args := []string{verb, "vm", "--wake-on-network=" + wake}
			if verb == "start" {
				args = append(args, "--detach", "--activity-timeout=5m", "--activity-disk-timeout=15m")
			} else {
				args = append(args, "--timeout=5m", "--disk-timeout=15m")
			}
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if got["activity_timeout"] != "5m" || got["activity_disk_timeout"] != "15m" || got["wake_on_network"] != wantWake {
				t.Fatalf("%s payload=%v", verb, got)
			}
		}
		template := newTemplateSaveCmd()
		if err := template.ParseFlags([]string{"--activity-timeout=5m", "--activity-disk-timeout=15m", "--wake-on-network=" + wake}); err != nil {
			t.Fatal(err)
		}
		got, err := templatePayloadFromFlags()
		if err != nil || got["activity_disk_timeout"] != "15m" || got["wake_on_network"] != wantWake {
			t.Fatalf("template=%v err=%v", got, err)
		}
	}
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid timer reached daemon")
		return control.Response{}, nil
	}
	for _, disk := range []string{"-1s", "1m", "5m"} {
		cmd := newStartCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"vm", "--detach", "--activity-timeout=5m", "--activity-disk-timeout=" + disk})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("accepted disk timeout %s", disk)
		}
	}
}
