package vmconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/virtio"
)

func TestParseVSockForwards(t *testing.T) {
	got, err := ParseVSockForwards([]string{"5500=/run/supervisor.sock", "5501=/run/other=socket"})
	if err != nil || got[5500] != "/run/supervisor.sock" || got[5501] != "/run/other=socket" {
		t.Fatalf("parse forwards: %v, %v", got, err)
	}
	for _, specs := range [][]string{
		{"0=/run/a"}, {"4294967296=/run/a"}, {"a=/run/a"}, {"5=relative"},
		{"5"}, {"5=/a", "5=/b"}, {"5=/a\x00b"},
	} {
		if _, err := ParseVSockForwards(specs); err == nil {
			t.Fatalf("accepted invalid mapping: %q", specs)
		}
	}
}

func TestBuildGuestInitiatedVSock(t *testing.T) {
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Build(Options{KernelPath: kernel, VSOCKForwards: []string{"5500=/run/supervisor.sock"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cfg.SnapshotConfig.Cmdline, "ginit.vsock_port") {
		t.Fatal("guest-initiated forward enabled the unrelated guest socket proxy")
	}
	found := false
	for _, device := range cfg.Devices {
		if _, ok := device.(*virtio.NetDevice); ok {
			t.Fatal("guest-initiated vsock unexpectedly attached a network device")
		}
		if vsock, ok := device.(*virtio.VSockDevice); ok {
			if vsock.GuestCID != 3 || vsock.Backend != nil || vsock.HostForwards[5500] != "/run/supervisor.sock" {
				t.Fatalf("unexpected vsock: %+v", vsock)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no vsock device attached")
	}
}

func TestBuildRejectsHostForwardsOnRestore(t *testing.T) {
	_, _, err := Build(Options{SnapshotPath: "/missing/snapshot", VSOCKForwards: []string{"5500=/run/host.sock"}})
	if err == nil || !strings.Contains(err.Error(), "cannot be restored") {
		t.Fatalf("snapshot restore accepted host forwards: %v", err)
	}
}
