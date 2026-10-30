package main

import (
	"strings"
	"testing"

	"kube-vm/control"
)

func TestStartPassesOptionalMAC(t *testing.T) {
	oldDial, oldMAC, oldTap, oldNAT := controlDial, macAddress, tapName, natMode
	t.Cleanup(func() { controlDial, macAddress, tapName, natMode = oldDial, oldMAC, oldTap, oldNAT })
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action != "start" || payload["mac"] != "02:00:00:00:00:01" {
			t.Fatalf("start request = %s %+v", action, payload)
		}
		return control.Response{OK: true, UID: "vm"}, nil
	}
	cmd := newStartCmd()
	cmd.SetArgs([]string{"--detach", "--nat", "--mac", "02:00:00:00:00:01"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestMACFlagRejectsMissingNICAndInvalidAddress(t *testing.T) {
	oldMAC, oldTap, oldNAT := macAddress, tapName, natMode
	t.Cleanup(func() { macAddress, tapName, natMode = oldMAC, oldTap, oldNAT })
	macAddress, tapName, natMode = "02:00:00:00:00:01", "", false
	if err := validateMACFlag(); err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatalf("MAC without interface: %v", err)
	}
	tapName, macAddress = "tap0", "ff:ff:ff:ff:ff:ff"
	if err := validateMACFlag(); err == nil {
		t.Fatal("accepted broadcast MAC")
	}
	macAddress = ""
	if err := validateMACFlag(); err != nil {
		t.Fatalf("optional MAC: %v", err)
	}
}

func TestTemplateSavePreservesMAC(t *testing.T) {
	oldMAC, oldTap := macAddress, tapName
	t.Cleanup(func() { macAddress, tapName = oldMAC, oldTap })
	cmd := newTemplateSaveCmd()
	if err := cmd.ParseFlags([]string{"--tap", "tap0", "--mac", "02:00:00:00:00:01"}); err != nil {
		t.Fatal(err)
	}
	payload, err := templatePayloadFromFlags()
	if err != nil {
		t.Fatal(err)
	}
	if payload["mac"] != "02:00:00:00:00:01" {
		t.Fatalf("template lost MAC: %+v", payload)
	}
}
