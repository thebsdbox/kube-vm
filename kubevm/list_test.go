package kubevm

import (
	"encoding/json"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/vmm"
	"kube-vm/vmnet"
)

func TestBaseDiskFromBlockSpecs(t *testing.T) {
	for _, tt := range []struct {
		name   string
		blocks []string
		want   string
	}{
		{"diskless", nil, ""},
		{"raw", []string{"/disks/base.img"}, "/disks/base.img"},
		{"cow", []string{"cow:/disks/base.img?overlay=%2Fvms%2Fvm.overlay"}, "/disks/base.img"},
		{"relative cow", []string{"cow:base.img?overlay=vm.overlay"}, "base.img"},
		{"file URL", []string{"file:///disks/base%20image.img"}, "/disks/base image.img"},
		{"legacy overlay", []string{"file:/disks/base.img?overlay=vm.overlay"}, "/disks/base.img"},
		{"prefer base", []string{"/disks/data.img", "cow:/disks/base.img?overlay=vm.overlay"}, "/disks/base.img"},
		{"memory only", []string{"mem:4096"}, ""},
		{"skip memory", []string{"mem:4096", "/disks/base.img"}, "/disks/base.img"},
		{"remote", []string{"https://example.org/base.img"}, "https://example.org/base.img"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := baseDiskFromBlockSpecs(tt.blocks); got != tt.want {
				t.Fatalf("base disk = %q, want %q", got, tt.want)
			}

		})
	}
}

func TestLifecycleStateReporting(t *testing.T) {
	c := &vmController{
		uid: "vm", vm: &vmm.VM{}, startedAt: time.Now().Add(-time.Minute),
		block: []string{"/disks/base.img"}, runDone: make(chan struct{}),
		closeDisks: func() {},
		nics:       []vmnet.NICStatsSource{frozenNICStats(vmnet.NICStats{Name: "eth0", RXBytes: 123})},
	}
	s := &vmServer{vms: map[string]*vmController{"vm": c}}
	check := func(want string) {
		t.Helper()
		for name, got := range map[string]string{
			"controller": c.Status(), "server": s.Status("vm"), "aggregate": s.Status(""),
			"list": s.List()[0].State, "webUI": s.vmStats()[0].State,
		} {
			if got != want {
				t.Errorf("%s state = %q, want %q", name, got, want)
			}
		}
		details, err := s.Examine("vm")
		if err != nil || details.State != want {
			t.Fatalf("examine = %+v, %v; want %q", details, err, want)
		}
	}
	check("running")
	for _, opts := range []control.PauseOptions{{}, {ToDisk: true}, {WakeOnNetwork: true}} {
		if err := s.PauseWithOptions("vm", opts); err != nil {
			t.Fatal(err)
		}
		check("paused")
		if err := s.Resume("vm"); err != nil {
			t.Fatal(err)
		}
		check("running")
	}
	if err := c.shutdown(func(*vmm.VM) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown("vm"); err != nil {
		t.Fatal(err)
	}
	check("stopped")
	if c.closeDisks != nil || c.consoleSession != nil || c.ctx != nil || c.cancel != nil {
		t.Fatal("stopped VM retained runtime resources")
	}
	if got := c.snapshot(time.Now()).NICs; len(got) != 1 || got[0].RXBytes != 123 {
		t.Fatalf("stopped VM lost network counters: %+v", got)
	}
	before := c.snapshot(time.Now())
	after := c.snapshot(time.Now().Add(time.Hour))
	if after.UptimeSec != before.UptimeSec || after.Block[0] != "/disks/base.img" {
		t.Fatalf("stopped metadata changed: before=%+v after=%+v", before, after)
	}
	if _, err := s.reserveStart("vm"); err == nil {
		t.Fatal("reused UID before old console cleanup completed")
	}
	close(c.runDone)
	release, err := s.reserveStart("vm")
	if err != nil {
		t.Fatalf("cannot reuse stopped UID: %v", err)
	}
	release()
	// Old run-loop completion must not erase the replacement's registry entry.
	replacement := &vmController{uid: "vm", vm: &vmm.VM{}}
	s.vms["vm"] = replacement
	c.finishRun(nil)
	if s.vms["vm"] != replacement {
		t.Fatal("old cleanup removed replacement VM")
	}
}

func TestGuestExitRemainsVisible(t *testing.T) {
	c := &vmController{uid: "guest", startedAt: time.Now().Add(-time.Minute)}
	s := &vmServer{vms: map[string]*vmController{"guest": c}}
	c.finishRun(nil)
	if rows := s.List(); len(rows) != 1 || rows[0].State != "stopped" {
		t.Fatalf("guest shutdown missing from list: %+v", rows)
	}
	if s.Status("") != "stopped" {
		t.Fatal("stopped guest reported as running")
	}
}
func TestListIncludesUptimeAndBaseDisk(t *testing.T) {
	s := &vmServer{vms: map[string]*vmController{
		"vm1": {
			uid: "vm1", startedAt: time.Now().Add(-3661 * time.Second),
			natGuestIP: "10.0.2.15", block: []string{"cow:/disks/ubuntu.img?overlay=vm1.overlay"},
		},
	}}
	rows := s.List()
	if len(rows) != 1 {
		t.Fatalf("list = %+v", rows)
	}
	if rows[0].UID != "vm1" || rows[0].IPAddress != "10.0.2.15" || rows[0].BaseDisk != "/disks/ubuntu.img" || rows[0].UptimeSec < 3661 || rows[0].UptimeSec > 3662 {
		t.Fatalf("summary = %+v", rows[0])
	}
	encoded, err := json.Marshal(control.Response{OK: true, VMs: rows})
	if err != nil {
		t.Fatal(err)
	}
	var decoded control.Response
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.VMs[0] != rows[0] {
		t.Fatalf("metadata changed over control API: %+v", decoded.VMs)
	}
}
