package main

import (
	"testing"

	"kube-vm/control"
)

func TestMemoryTemplateExplicitDisable(t *testing.T) {
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	saved := map[string]any{"mem": 2048, "memory_balancing": true, "memory_min": 768}
	var got map[string]any
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action == "configs-list" {
			return control.Response{OK: true, Configs: []map[string]any{{"name": "balanced", "payload": saved}}}, nil
		}
		if action != "start" {
			t.Fatalf("unexpected action %q", action)
		}
		got = payload
		return control.Response{OK: true, UID: "test"}, nil
	}
	cmd := newRootCmd()
	cmd.SetArgs([]string{"template", "start", "balanced", "--detach", "--memory-balancing=false"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got["memory_balancing"] != false {
		t.Fatalf("explicit disable missing: %+v", got)
	}
	if _, exists := got["memory_min"]; exists {
		t.Fatalf("inherited floor not removed: %+v", got)
	}
	if saved["memory_balancing"] != true || saved["memory_min"] != 768 {
		t.Fatal("launch override modified saved template")
	}
}
