package main

import (
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/vmconfig"
)

func resetAutoCOWFlags(t *testing.T) {
	t.Helper()
	resetStartDisks(t)
	oldAuto, oldSnapshot, oldBase, oldUID, oldDetach := autoCOW, snapshot, baseDisk, uid, detach
	autoCOW, snapshot, baseDisk, uid, detach = false, "", "", "", false
	t.Cleanup(func() {
		autoCOW, snapshot, baseDisk, uid, detach = oldAuto, oldSnapshot, oldBase, oldUID, oldDetach
	})
}

func TestStartAutoCOWPayload(t *testing.T) {
	manual, err := vmconfig.EncodeCOWBlockSpec("/base.img", "/manual.overlay")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		flags  []string
		auto   bool
		blocks []string
		base   string
	}{
		{"multiple blocks", []string{"--auto-cow", "--block", "/one.img", "--block", "/two.img", "--block", "/read.img:ro"}, true, []string{"/one.img", "/two.img", "/read.img:ro"}, ""},
		{"base disk", []string{"--auto-cow", "--base-disk", "base.img"}, true, []string{}, "base.img"},
		{"manual cow", []string{"--auto-cow", "--cow-block", "/base.img=/manual.overlay"}, true, []string{manual}, ""},
		{"mixed cow", []string{"--auto-cow", "--block", "/one.img", "--cow-block", "/base.img=/manual.overlay"}, true, []string{"/one.img", manual}, ""},
		{"existing base disk", []string{"--base-disk", "base.img"}, false, []string{}, "base.img"},
		{"existing manual cow", []string{"--cow-block", "/base.img=/manual.overlay"}, false, []string{manual}, ""},
		{"disabled with snapshot", []string{"--auto-cow=false", "--snapshot", "checkpoint"}, false, []string{}, ""},
	} {
		for _, command := range []string{"start", "run"} {
			t.Run(command+"/"+test.name, func(t *testing.T) {
				resetAutoCOWFlags(t)
				oldDial := controlDial
				t.Cleanup(func() { controlDial = oldDial })
				calls := 0
				controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
					calls++
					if action != "start" || payload["auto_cow"] != test.auto {
						t.Fatalf("action=%q payload=%#v", action, payload)
					}
					if !reflect.DeepEqual(payload["block"], test.blocks) {
						t.Fatalf("blocks = %#v, want %#v", payload["block"], test.blocks)
					}
					if test.base != "" && payload["base_disk"] != test.base {
						t.Fatalf("base_disk = %v, want %q", payload["base_disk"], test.base)
					}
					return control.Response{OK: true, UID: "vm"}, nil
				}
				cmd := newRootCmd()
				cmd.SetArgs(append([]string{command, "--detach"}, test.flags...))
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				if calls != 1 {
					t.Fatalf("daemon calls = %d, want 1", calls)
				}
			})
		}
	}
}

func TestAutoCOWValidationBeforeDaemon(t *testing.T) {
	for _, prefix := range [][]string{{"start", "--detach"}, {"run", "--detach"}, {"template", "save", "auto"}} {
		for _, test := range []struct {
			name  string
			flags []string
			want  string
		}{
			{"no image", nil, "requires --base-disk or a block input"},
			{"empty image", []string{"--block", " ", "--base-disk", " "}, "requires --base-disk or a block input"},
			{"iso only", []string{"--iso", "install.iso"}, "requires --base-disk or a block input"},
			{"snapshot", []string{"--snapshot", "checkpoint"}, "cannot be combined with --snapshot"},
			{"snapshot with block", []string{"--snapshot", "checkpoint", "--block", "/disk.img"}, "cannot be combined with --snapshot"},
			{"snapshot with base", []string{"--snapshot", "checkpoint", "--base-disk", "base.img"}, "cannot be combined with --snapshot"},
		} {
			t.Run(strings.Join(prefix, " ")+"/"+test.name, func(t *testing.T) {
				resetAutoCOWFlags(t)
				oldDial := controlDial
				t.Cleanup(func() { controlDial = oldDial })
				controlDial = func(string, string, map[string]any) (control.Response, error) {
					t.Fatal("invalid auto-cow request reached daemon")
					return control.Response{}, nil
				}
				cmd := newRootCmd()
				args := append(append([]string{}, prefix...), "--auto-cow")
				cmd.SetArgs(append(args, test.flags...))
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want %q", err, test.want)
				}
			})
		}
	}
}

func TestTemplateAutoCOWPersistenceAndStart(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			resetAutoCOWFlags(t)
			oldDial := controlDial
			t.Cleanup(func() { controlDial = oldDial })
			var stored map[string]any
			starts := 0
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				switch action {
				case "configs-list":
					var configs []map[string]any
					if stored != nil {
						configs = append(configs, stored)
					}
					return control.Response{OK: true, Configs: configs}, nil
				case "config-save":
					// Simulate catalog JSON persistence, including []any blocks.
					raw, err := json.Marshal(payload)
					if err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(raw, &stored); err != nil {
						t.Fatal(err)
					}
					stored["id"] = "auto-template"
					return control.Response{OK: true, Config: stored}, nil
				case "start":
					starts++
					if payload["auto_cow"] != enabled || !reflect.DeepEqual(payload["block"], []any{"/disk.img"}) {
						t.Fatalf("template start payload = %#v", payload)
					}
					return control.Response{OK: true, UID: "vm"}, nil
				default:
					t.Fatalf("unexpected action %q", action)
					return control.Response{}, nil
				}
			}
			cmd := newRootCmd()
			args := []string{"template", "save", "auto", "--block", "/disk.img"}
			if enabled {
				args = append(args, "--auto-cow")
			}
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if stored == nil || stored["payload"].(map[string]any)["auto_cow"] != enabled {
				t.Fatalf("saved template = %#v", stored)
			}
			cmd = newRootCmd()
			cmd.SetArgs([]string{"template", "start", "auto", "--detach", "--count", "2"})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if starts != 2 {
				t.Fatalf("starts = %d, want 2", starts)
			}
		})
	}
}

func TestTemplateAutoCOWRejectsInvalidSavedPayload(t *testing.T) {
	for name, payload := range map[string]map[string]any{
		"no image": {"auto_cow": true},
		"snapshot": {"auto_cow": true, "base_disk": "base.img", "snapshot": "checkpoint"},
	} {
		t.Run(name, func(t *testing.T) {
			resetAutoCOWFlags(t)
			oldDial := controlDial
			t.Cleanup(func() { controlDial = oldDial })
			calls := 0
			controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
				calls++
				if action != "configs-list" {
					t.Fatalf("invalid template reached %q", action)
				}
				return control.Response{OK: true, Configs: []map[string]any{{"name": "invalid", "payload": payload}}}, nil
			}
			if _, err := saveTemplate("unused", "invalid", payload); err == nil || calls != 0 {
				t.Fatalf("save error = %v, daemon calls = %d", err, calls)
			}
			cmd := newTemplateStartCmd()
			cmd.SetArgs([]string{"invalid", "--detach"})
			cmd.SetErr(io.Discard)
			if err := cmd.Execute(); err == nil || calls != 1 {
				t.Fatalf("start error = %v, daemon calls = %d", err, calls)
			}
		})
	}
}

func TestAutoCOWValidationAcceptsWebCustomBaseTemplates(t *testing.T) {
	if err := validateAutoCOWPayload(map[string]any{"auto_cow": true, "cow_base": "/images/base.raw"}); err != nil {
		t.Fatalf("web-saved custom base must remain usable from the CLI: %v", err)
	}
	if err := validateAutoCOWPayload(map[string]any{"auto_cow": "true", "cow_base": "/images/base.raw"}); err == nil {
		t.Fatal("accepted a non-boolean option in a saved template")
	}
}
