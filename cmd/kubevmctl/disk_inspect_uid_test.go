package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/pkg/diskimage"
)

func inspectionTestSpec(base, overlay string) string {
	return (&url.URL{Scheme: "cow", Path: base, RawQuery: url.Values{"overlay": {overlay}}.Encode()}).String()
}

func TestInspectionCOWPaths(t *testing.T) {
	for _, test := range []struct {
		name, spec, base, overlay, wantError string
		cow                                bool
	}{
		{name: "canonical", spec: "cow:/base.img?overlay=%2Fvm.overlay", base: "/base.img", overlay: "/vm.overlay", cow: true},
		{name: "escaped paths", spec: inspectionTestSpec("/base #1.img", "/vm #1+2.overlay"), base: "/base #1.img", overlay: "/vm #1+2.overlay", cow: true},
		{name: "legacy file", spec: "file:///base.img?overlay=/vm.overlay", base: "/base.img", overlay: "/vm.overlay", cow: true},
		{name: "legacy path", spec: "/base.img?overlay=/vm.overlay", base: "/base.img", overlay: "/vm.overlay", cow: true},
		{name: "raw", spec: "/base.img:ro"},
		{name: "http", spec: "https://example.test/base.img"},
		{name: "memory", spec: "mem:4096"},
		{name: "missing overlay", spec: "cow:/base.img", wantError: "overlay path"},
		{name: "missing base", spec: "cow:?overlay=/vm.overlay", wantError: "base path"},
		{name: "duplicate overlay", spec: "cow:/base.img?overlay=/one&overlay=/two", wantError: "exactly one"},
		{name: "empty legacy overlay", spec: "file:/base.img?overlay=", wantError: "overlay path"},
		{name: "relative base", spec: "cow:base.img?overlay=/vm.overlay", wantError: "relative"},
		{name: "relative overlay", spec: "cow:/base.img?overlay=vm.overlay", wantError: "relative"},
		{name: "remote overlay", spec: "https://example.test/base.img?overlay=/vm.overlay", wantError: "local file"},
		{name: "invalid escape", spec: "cow:/base.img?overlay=%xx", wantError: "block query"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, overlay, cow, err := inspectionCOWPaths(test.spec)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error = %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil || base != test.base || overlay != test.overlay || cow != test.cow {
				t.Fatalf("paths = %q %q %t %v", base, overlay, cow, err)
			}
		})
	}
}

func TestSelectInspectionDisk(t *testing.T) {
	specs := []string{"/raw.img", "cow:/one.img?overlay=/one.overlay", "file:/two.img?overlay=/two.overlay"}
	if _, err := selectInspectionDisk(specs, -1); err == nil || !strings.Contains(err.Error(), "indices 1, 2") {
		t.Fatalf("ambiguous disks: %v", err)
	}
	for _, index := range []int{1, 2} {
		target, err := selectInspectionDisk(specs, index)
		if err != nil || target.Index != index {
			t.Fatalf("select %d: %+v %v", index, target, err)
		}
	}
	for _, index := range []int{-2, 0, 3} {
		if _, err := selectInspectionDisk(specs, index); err == nil {
			t.Fatalf("accepted invalid index %d", index)
		}
	}
	target, err := selectInspectionDisk(specs[:2], -1)
	if err != nil || target.Index != 1 || target.Base != "/one.img" || target.Overlay != "/one.overlay" {
		t.Fatalf("automatic selection: %+v %v", target, err)
	}
	if _, err := selectInspectionDisk(specs[:1], -1); err == nil || !strings.Contains(err.Error(), "no local CoW") {
		t.Fatalf("no CoW disk: %v", err)
	}
}

func TestDiskInspectUIDResolvesPrefixAndLocalPaths(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	base, overlay := inspectionCLIFixture(t)
	for _, state := range []string{"paused", "stopped"} {
		t.Run(state, func(t *testing.T) {
			calls := 0
			controlDial = func(socket, action string, payload map[string]any) (control.Response, error) {
				if socket != "inspection.sock" {
					t.Fatalf("wrong socket %q", socket)
				}
				calls++
				if action == "list" {
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm123"}, {UID: "other"}}}, nil
				}
				if action != "examine" || payload["uid"] != "vm123" {
					t.Fatalf("unexpected state-changing or wrong-UID request: %s %+v", action, payload)
				}
				blocks := []string{"/raw.img", inspectionTestSpec(base, overlay)}
				if state == "stopped" {
					blocks = append(blocks, "cow:/other.img?overlay=/other.overlay")
				}
				return control.Response{OK: true, VM: &control.VMDetails{UID: "vm123", State: state, StartedAt: "start", Block: blocks}}, nil
			}
			cmd := newRootCmd()
			cmd.PersistentPreRunE = nil // isolate path resolution from shared config loading
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			args := []string{"disk", "inspect", "--uid", "vm"}
			if state == "stopped" {
				// Also exercise the inherited flag before subcommands and an
				// explicit index when another CoW disk is attached.
				args = []string{"--uid", "vm", "disk", "inspect", "--disk", "1"}
			}
			cmd.SetArgs(append(args, "--socket", "inspection.sock", "--blocks-only", "--json"))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			var report diskimage.Inspection
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report.Base.Path != base || report.Overlay.Path != overlay || report.Storage.DifferentBytes != 1 || calls != 3 {
				t.Fatalf("UID report: %+v; calls=%d", report, calls)
			}
		})
	}
}

func TestDiskInspectUIDValidationNeverActs(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		t.Fatalf("invalid arguments must not contact daemon: %s", action)
		return control.Response{}, nil
	}
	for _, args := range [][]string{
		{"disk", "inspect", "--uid", "vm", "--base", "/base.img"},
		{"disk", "inspect", "--uid", "vm", "--overlay", "/vm.overlay"},
		{"disk", "inspect", "--uid", "vm", "--disk", "-1"},
		{"disk", "inspect", "--base", "/base.img", "--overlay", "/vm.overlay", "--disk", "0"},
	} {
		cmd := newRootCmd()
		cmd.PersistentPreRunE = nil
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatalf("accepted invalid arguments %v", args)
		}
	}
}

func TestResolveInspectionVMRejectsUnsafeStatesAndResponses(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	for _, test := range []struct {
		name string
		resp control.Response
		err  error
	}{
		{name: "running", resp: control.Response{OK: true, VM: &control.VMDetails{UID: "vm", State: "running"}}},
		{name: "idle", resp: control.Response{OK: true, VM: &control.VMDetails{UID: "vm", State: "idle"}}},
		{name: "unknown state", resp: control.Response{OK: true, VM: &control.VMDetails{UID: "vm"}}},
		{name: "missing VM", resp: control.Response{OK: true}},
		{name: "wrong VM", resp: control.Response{OK: true, VM: &control.VMDetails{UID: "other", State: "stopped"}}},
		{name: "daemon rejection", resp: control.Response{Error: "permission denied"}},
		{name: "socket failure", err: errors.New("socket unavailable")},
	} {
		t.Run(test.name, func(t *testing.T) {
			controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
				if action == "list" {
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
				}
				if action != "examine" {
					t.Fatalf("unexpected action %s", action)
				}
				return test.resp, test.err
			}
			if _, err := resolveInspectionVM("sock", "vm", -1); err == nil {
				t.Fatal("accepted unsafe discovery")
			}
		})
	}
}

func TestVerifyInspectionVMDetectsResumeRestartAndDiskChanges(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	target := &inspectionVMTarget{UID: "vm", Index: 0, Base: "/base.img", Overlay: "/vm.overlay", StartedAt: "start"}
	for _, test := range []struct{ state, start, spec string }{
		{"running", "start", inspectionTestSpec(target.Base, target.Overlay)},
		{"stopped", "restart", inspectionTestSpec(target.Base, target.Overlay)},
		{"stopped", "start", inspectionTestSpec(target.Base, "/other.overlay")},
		{"stopped", "start", "/raw.img"},
	} {
		controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
			if action != "examine" || payload["uid"] != target.UID {
				t.Fatalf("unexpected verification: %s %+v", action, payload)
			}
			return control.Response{OK: true, VM: &control.VMDetails{UID: "vm", State: test.state, StartedAt: test.start, Block: []string{test.spec}}}, nil
		}
		if err := verifyInspectionVM("sock", target); err == nil {
			t.Fatalf("accepted unstable VM %+v", test)
		}
	}
}

func TestDiskInspectUIDFlagConsumesSeparateValue(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	for _, args := range [][]string{
		{"disk", "inspect", "--uid", "93zf3s"},
		{"disk", "inspect", "--uid=93zf3s"},
		{"disk", "inspect", "-u", "93zf3s"},
		{"--uid", "93zf3s", "disk", "inspect"},
		{"disk", "--uid", "93zf3s", "inspect"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			examined := false
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				if action == "list" {
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "93zf3s"}}}, nil
				}
				if action != "examine" || payload["uid"] != "93zf3s" {
					t.Fatalf("unexpected request: %s %+v", action, payload)
				}
				examined = true
				// No disk fixtures needed: reaching the expected safety error
				// proves Cobra consumed the value and UID discovery ran.
				return control.Response{OK: true, VM: &control.VMDetails{UID: "93zf3s", State: "running"}}, nil
			}
			cmd := newRootCmd()
			cmd.PersistentPreRunE = nil
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(args)
			err := cmd.Execute()
			if !examined || err == nil || !strings.Contains(err.Error(), "stop or pause") {
				t.Fatalf("UID argument was not consumed correctly: examined=%t error=%v", examined, err)
			}
		})
	}
}

func TestDiskInspectUIDFlagRequiresValue(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		t.Fatalf("missing UID value must not contact daemon: %s", action)
		return control.Response{}, nil
	}
	cmd := newRootCmd()
	cmd.PersistentPreRunE = nil
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"disk", "inspect", "--uid"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "needs an argument") {
		t.Fatalf("missing UID value: %v", err)
	}
}