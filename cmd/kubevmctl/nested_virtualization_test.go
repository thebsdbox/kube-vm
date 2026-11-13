package main

import (
	"bytes"
	"testing"

	"kube-vm/control"
)

func TestStartNestedVirtualizationOptIn(t *testing.T) {
	resetStartDisks(t)
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	called := false
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		called = true
		if action != "start" || payload["nested_virtualization"] != true {
			t.Fatalf("unexpected start request: action=%q payload=%#v", action, payload)
		}
		return control.Response{OK: true, UID: "vm"}, nil
	}
	cmd := newRootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"start", "--detach", "--base-disk", "base.ext4", "--nested-virtualization"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("start request was not sent")
	}
}

func TestStartRejectsNestedVirtualizationWithSnapshot(t *testing.T) {
	resetStartDisks(t)
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("incompatible start request reached daemon")
		return control.Response{}, nil
	}
	cmd := newRootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"start", "--detach", "--snapshot", "checkpoint", "--nested-virtualization"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("accepted nested virtualization with snapshot restore")
	}
}
