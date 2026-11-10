package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"kube-vm/control"
)

func TestListDisplaysUptimeAndBaseDisk(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		if action != "list" {
			t.Fatalf("action = %q, want list", action)
		}
		return control.Response{OK: true, VMs: []control.VMSummary{
			{UID: "ubuntu", State: "running", IPAddress: "10.0.2.15", UptimeSec: 90061, BaseDisk: "/var/lib/kube-vm/base-disks/ubuntu.img"},
			{UID: "diskless", State: "running"},
		}}, nil
	}
	var out bytes.Buffer
	cmd := newListCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected header and two rows, got %q", out.String())
	}
	for _, column := range []string{"UID", "STATE", "IP", "UPTIME", "BASE DISK"} {
		if !strings.Contains(lines[0], column) {
			t.Errorf("header missing %q: %q", column, lines[0])
		}
	}
	if got := strings.Join(strings.Fields(lines[1]), " "); got != "ubuntu running 10.0.2.15 25h1m1s /var/lib/kube-vm/base-disks/ubuntu.img" {
		t.Errorf("VM row = %q", got)
	}
	if got := strings.Join(strings.Fields(lines[2]), " "); got != "diskless running - 0s -" {
		t.Errorf("diskless row = %q", got)
	}
}

func TestListEmptyOutput(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, _ string, _ map[string]any) (control.Response, error) {
		return control.Response{OK: true}, nil
	}

	var out bytes.Buffer
	cmd := newListCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "no VMs\n" {
		t.Fatalf("output = %q", out.String())
	}
}

func TestListUIDFlagPrintsOnlyUIDs(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		if action != "list" {
			t.Fatalf("action = %q, want list", action)
		}
		return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm-a"}, {UID: "vm-b"}}}, nil
	}

	cmd := newRootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"list", "-u"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"list", "-u"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(buf.String()); got != "vm-a\nvm-b" {
		t.Fatalf("uids-only output = %q, want %q", got, "vm-a\nvm-b")
	}
}

func TestListUIDSwitchDoesNotRequireTarget(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		if action != "list" {
			t.Fatalf("unexpected action %q", action)
		}
		return control.Response{OK: true, VMs: []control.VMSummary{{UID: "93zf3s"}}}, nil
	}
	for _, flag := range []string{"--uid", "-u"} {
		cmd := newRootCmd()
		cmd.PersistentPreRunE = nil
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"list", flag})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if out.String() != "93zf3s\n" {
			t.Fatalf("%s output = %q", flag, out.String())
		}
	}
}

func TestStatsCommandShowsSummaryAndGraphs(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		switch action {
		case "stats":
			return control.Response{OK: true, Stats: &control.StatsSnapshot{
				Daemon: control.DaemonStats{State: "running", VMTotal: 1, RSSBytes: 64 << 20},
				VMs: []control.VMDetails{{UID: "vm-a", State: "running", MemMiB: 2048, HostCPUPct: 42.5, HostMemBytes: 1024 * 1024 * 1024, NATGuestIP: "10.0.2.15"}},
			}}, nil
		default:
			t.Fatalf("unexpected action %q", action)
			return control.Response{}, nil
		}
	}
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"stats", "--once"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "vm-a") || !strings.Contains(got, "CPU") || !strings.Contains(got, "Memory") {
		t.Fatalf("stats output = %q; want VM summary and graph labels", got)
	}
}

func TestListAndStatusDisplayLifecycleStates(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	for _, state := range []string{"running", "paused", "stopped"} {
		t.Run(state, func(t *testing.T) {
			controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
				return control.Response{
					OK: true, UID: "vm", State: state,
					VMs: []control.VMSummary{{UID: "vm", State: state}},
				}, nil
			}
			for _, cmd := range []*cobra.Command{newListCmd(), newStatusCmd()} {
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetArgs(nil)
				uid = "vm"
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), state) {
					t.Fatalf("%s output missing %q: %s", cmd.Name(), state, out.String())
				}
			}
		})
	}
}
