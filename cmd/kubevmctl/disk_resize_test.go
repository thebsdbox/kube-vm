package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestDiskResizeCommand(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	for _, test := range []struct {
		name     string
		args     []string
		disk     any
		live     bool
		contains string
	}{
		{"live auto disk", []string{"disk", "resize", "web", "--size", "10G"}, nil, true, "new capacity now"},
		{"stopped selected disk", []string{"disk", "resize", "--uid", "web", "--disk", "1", "--size", "10GiB"}, 1, false, "on its next start"},
		{"json", []string{"disk", "resize", "web", "--size", "10737418240", "--json"}, nil, true, `"size_bytes": 10737418240`},
	} {
		t.Run(test.name, func(t *testing.T) {
			uid = ""
			var request map[string]any
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				switch action {
				case "list":
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "web-123"}}}, nil
				case "disk-resize":
					request = payload
					return control.Response{OK: true, UID: "web-123", DiskResize: &control.DiskResizeResult{
						UID: "web-123", Disk: 1, PreviousBytes: 3 << 30, SizeBytes: 10 << 30, Live: test.live,
					}}, nil
				}
				t.Fatalf("unexpected action %q", action)
				return control.Response{}, nil
			}
			var out bytes.Buffer
			cmd := newRootCmd()
			cmd.SetOut(&out)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(test.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if request["uid"] != "web-123" || request["size"] != int64(10<<30) || request["disk"] != test.disk {
				t.Fatalf("request = %#v", request)
			}
			if !strings.Contains(out.String(), test.contains) {
				t.Fatalf("output = %q, want %q", out.String(), test.contains)
			}
			if !strings.Contains(test.name, "json") && !strings.Contains(out.String(), "resize2fs") {
				t.Fatalf("output lacks the guest filesystem hint: %q", out.String())
			}
		})
	}
	for _, args := range [][]string{
		{"disk", "resize", "web"},
		{"disk", "resize", "web", "--size", "10 bananas"},
		{"disk", "resize", "web", "--size", "1000"},
		{"disk", "resize", "web", "--size", "10G", "--disk", "-2"},
		{"disk", "resize", "--size", "10G"},
	} {
		uid = ""
		controlDial = func(string, string, map[string]any) (control.Response, error) {
			t.Fatalf("invalid resize %v reached the daemon", args)
			return control.Response{}, nil
		}
		cmd := newRootCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatalf("invalid resize %v accepted", args)
		}
	}
}

func TestStartAndTemplateDiskSizePayload(t *testing.T) {
	for _, prefix := range [][]string{{"start", "--detach"}, {"template", "save", "sized"}} {
		t.Run(prefix[0], func(t *testing.T) {
			resetAutoCOWFlags(t)
			oldDiskSize, oldDial := diskSize, controlDial
			t.Cleanup(func() { diskSize, controlDial = oldDiskSize, oldDial })
			var got any
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				switch action {
				case "start":
					got = payload["disk_size"]
					return control.Response{OK: true, UID: "vm"}, nil
				case "config-save":
					got = payload["payload"].(map[string]any)["disk_size"]
					return control.Response{OK: true, Config: map[string]any{"name": "sized", "id": "sized"}}, nil
				}
				return control.Response{OK: true}, nil
			}
			cmd := newRootCmd()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append(append([]string{}, prefix...), "--base-disk", "ubuntu.img", "--disk-size", "10G"))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if got != "10G" {
				t.Fatalf("disk_size = %#v, want 10G", got)
			}
			for _, flags := range [][]string{{"--disk-size", "lots"}, {"--disk-size", "10G", "--snapshot", "checkpoint"}} {
				controlDial = func(string, string, map[string]any) (control.Response, error) {
					t.Fatal("invalid disk size reached the daemon")
					return control.Response{}, nil
				}
				cmd := newRootCmd()
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				cmd.SetArgs(append(append([]string{}, prefix...), flags...))
				if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--disk-size") {
					t.Fatalf("flags %v error = %v", flags, err)
				}
			}
		})
	}
}
