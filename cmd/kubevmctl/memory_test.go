package main

import (
	"strings"
	"testing"

	"kube-vm/control"
)

func TestMemoryLaunchAndTemplatePayload(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	for _, verb := range []string{"start", "run", "template"} {
		var got map[string]any
		controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
			if action == "configs-list" {
				return control.Response{OK: true, Configs: []map[string]any{}}, nil
			}
			if action == "config-save" {
				got = payload["payload"].(map[string]any)
				return control.Response{OK: true, Config: map[string]any{"name": "balanced", "id": "test"}}, nil
			}
			if action != "start" {
				t.Fatalf("unexpected action %q", action)
			}
			got = payload
			return control.Response{OK: true, UID: "test"}, nil
		}
		cmd := newRootCmd()
		args := []string{verb, "--detach"}
		if verb == "template" {
			args = []string{"template", "save", "balanced"}
		}
		cmd.SetArgs(append(args, "--mem=2048", "--memory-balancing", "--memory-min=768"))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if got["memory_balancing"] != true || got["memory_min"] != 768 || got["mem"] != 2048 {
			t.Fatalf("%s: %+v", verb, got)
		}
	}
}

func TestMemoryStartDefaultAndInvalidFlags(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	var got map[string]any
	controlDial = func(_ string, _ string, payload map[string]any) (control.Response, error) {
		got = payload
		return control.Response{OK: true, UID: "test"}, nil
	}
	cmd := newRootCmd()
	cmd.SetArgs([]string{"start", "--detach"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, exists := got["memory_min"]; exists || got["memory_balancing"] == true {
		t.Fatalf("default payload changed: %+v", got)
	}
	cmd = newRootCmd()
	cmd.SetArgs([]string{"start", "--detach", "--memory-balancing=false"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if value, present := got["memory_balancing"]; !present || value != false {
		t.Fatalf("explicit disable not propagated: %+v", got)
	}
	controlDial = func(_ string, _ string, _ map[string]any) (control.Response, error) {
		t.Fatal("invalid memory reached daemon")
		return control.Response{}, nil
	}
	for _, args := range [][]string{
		{"--memory-min=64"},
		{"--memory-balancing", "--memory-min=0"},
		{"--memory-balancing", "--memory-min=-1"},
		{"--memory-balancing", "--memory-min=1025"},
	} {
		cmd := newRootCmd()
		cmd.SetArgs(append([]string{"start", "--detach"}, args...))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "memory_min") {
			t.Fatalf("args=%v err=%v", args, err)
		}
	}
}
