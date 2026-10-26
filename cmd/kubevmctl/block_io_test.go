package main

import (
	"strings"
	"testing"

	"kube-vm/control"
)

func TestStartIOUringPayload(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	for _, verb := range []string{"start", "run"} {
		for _, enabled := range []bool{false, true} {
			var got map[string]any
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				if action != "start" {
					t.Fatalf("action = %q", action)
				}
				got = payload
				return control.Response{OK: true, UID: "test"}, nil
			}
			cmd := newRootCmd()
			args := []string{verb, "--detach"}
			depth := 32
			if enabled {
				args = append(args, "--io-uring-block", "--io-uring-queue-depth", "64", "--snapshot", "saved.vm")
				depth = 64
			}
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if got["io_uring_block"] != enabled || got["io_uring_queue_depth"] != depth {
				t.Fatalf("%s payload = %+v", verb, got)
			}
		}
	}
}

func TestStartRejectsIOUringDepthBeforeDial(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	controlDial = func(_ string, _ string, _ map[string]any) (control.Response, error) {
		t.Fatal("invalid depth reached daemon")
		return control.Response{}, nil
	}
	for _, depth := range []string{"-1", "257"} {
		cmd := newRootCmd()
		cmd.SetArgs([]string{"start", "--detach", "--io-uring-block", "--io-uring-queue-depth", depth})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "queue depth") {
			t.Fatalf("depth %s: error = %v", depth, err)
		}
	}
}
