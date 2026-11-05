package main

import (
	"errors"
	"io"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestActivityTimeoutCommand(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	for _, timeout := range []string{"5m", "0"} {
		calls := 0
		controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
			if action == "list" {
				return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm-123", State: "idle"}}}, nil
			}
			calls++
			if action != "activity-timeout" || payload["uid"] != "vm-123" || payload["activity_timeout"] != timeout {
				t.Fatalf("action=%s payload=%v", action, payload)
			}
			return control.Response{OK: true, UID: "vm-123"}, nil
		}
		cmd := newActivityTimeoutCmd()
		cmd.SetOut(io.Discard)
		cmd.SetArgs([]string{"vm", "--timeout", timeout})
		if err := cmd.Execute(); err != nil || calls != 1 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	}
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid duration reached daemon")
		return control.Response{}, nil
	}
	for _, args := range [][]string{{"vm"}, {"vm", "--timeout=-1s"}, {"vm", "--timeout=nonsense"}} {
		cmd := newActivityTimeoutCmd()
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
		}
		return control.Response{Error: "policy failed"}, nil
	}
	cmd := newActivityTimeoutCmd()
	cmd.SetArgs([]string{"vm", "--timeout=5m"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "policy failed") {
		t.Fatalf("daemon error lost: %v", err)
	}
}

func TestStartAndTemplateActivityTimeout(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	for _, timeout := range []string{"0", "5m"} {
		var got map[string]any
		controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
			if action != "start" {
				return control.Response{}, errors.New("unexpected action")
			}
			got = payload
			return control.Response{OK: true, UID: "vm"}, nil
		}
		cmd := newStartCmd()
		cmd.SetArgs([]string{"vm", "--detach", "--activity-timeout=" + timeout})
		if err := cmd.Execute(); err != nil || got["activity_timeout"] != timeout {
			t.Fatalf("start payload=%v err=%v", got, err)
		}
		template := newTemplateSaveCmd()
		if err := template.ParseFlags([]string{"--activity-timeout=" + timeout}); err != nil {
			t.Fatal(err)
		}
		payload, err := templatePayloadFromFlags()
		if err != nil || payload["activity_timeout"] != timeout {
			t.Fatalf("template payload=%v err=%v", payload, err)
		}
	}
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid start reached daemon")
		return control.Response{}, nil
	}
	cmd := newStartCmd()
	cmd.SetArgs([]string{"--detach", "--activity-timeout=-1s"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("negative start timeout accepted")
	}
}
