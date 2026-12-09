package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestStartOutputContainsOnlyUIDs(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"generated", []string{"start"}, "generated-vm\n"},
		{"explicit", []string{"start", "my-vm"}, "my-vm\n"},
		{"run alias", []string{"run"}, "generated-vm\n"},
		{"template", []string{"template", "start", "nginx"}, "generated-vm\n"},
		{"template override", []string{"template", "start", "nginx", "--uid", "my-vm"}, "my-vm\n"},
		{"multiple", []string{"template", "start", "nginx", "--count", "3"}, "nginx-0\nnginx-1\nnginx-2\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetAutoCOWFlags(t)
			oldDial := controlDial
			t.Cleanup(func() { controlDial = oldDial })
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				switch action {
				case "configs-list":
					return control.Response{OK: true, Configs: []map[string]any{
						{"name": "nginx", "payload": map[string]any{"kernel": "bzImage"}},
					}}, nil
				case "start":
					id, _ := payload["uid"].(string)
					if id == "" {
						id = "generated-vm"
					}
					return control.Response{OK: true, UID: id}, nil
				default:
					t.Fatalf("unexpected action %q", action)
					return control.Response{}, nil
				}
			}
			cmd := newRootCmd()
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs(append(test.args, "--detach"))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if stdout.String() != test.want || stderr.Len() != 0 {
				t.Fatalf("stdout = %q, stderr = %q; want %q and no diagnostics", stdout.String(), stderr.String(), test.want)
			}
		})
	}
}

func TestStartFailureDoesNotPrintUID(t *testing.T) {
	for _, args := range [][]string{{"start"}, {"template", "start", "nginx"}} {
		for _, dialError := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/dialError=%t", strings.Join(args, " "), dialError), func(t *testing.T) {
				resetAutoCOWFlags(t)
				oldDial := controlDial
				t.Cleanup(func() { controlDial = oldDial })
				controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
					if action == "configs-list" {
						return control.Response{OK: true, Configs: []map[string]any{
							{"name": "nginx", "payload": map[string]any{"kernel": "bzImage"}},
						}}, nil
					}

					if dialError {
						return control.Response{}, errors.New("start failed")
					}
					return control.Response{OK: false, UID: "not-started", Error: "start failed"}, nil
				}
				cmd := newRootCmd()
				var stdout, stderr bytes.Buffer
				cmd.SetOut(&stdout)
				cmd.SetErr(&stderr)
				cmd.SetArgs(append(args, "--detach"))
				if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "start failed") {
					t.Fatalf("error = %v, want start failure", err)
				}
				if stdout.Len() != 0 || !strings.Contains(stderr.String(), "start failed") {
					t.Fatalf("stdout = %q, stderr = %q; want only a failure diagnostic", stdout.String(), stderr.String())
				}
			})
		}
	}
}

func TestStartStoppedUsesSavedConfiguration(t *testing.T) {
	for _, explicitBoot := range []bool{false, true} {
		t.Run(fmt.Sprint(explicitBoot), func(t *testing.T) {
			resetAutoCOWFlags(t)
			oldDial := controlDial
			t.Cleanup(func() { controlDial = oldDial })
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				if action != "start" || payload["uid"] != "guest" {
					t.Fatalf("request: %s %v", action, payload)
				}
				if !explicitBoot && len(payload) != 1 {
					t.Fatalf("restart overrides saved configuration: %v", payload)
				}
				if explicitBoot && payload["kernel"] != "custom-kernel" {
					t.Fatalf("creation lost explicit boot options: %v", payload)
				}
				return control.Response{OK: true, UID: "guest"}, nil
			}
			cmd := newRootCmd()
			cmd.SetOut(&bytes.Buffer{})
			args := []string{"start", "guest", "--detach"}
			if explicitBoot {
				args = append(args, "--kernel", "custom-kernel")
			}
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
