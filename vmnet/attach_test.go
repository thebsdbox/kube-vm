package vmnet

import (
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"

	"kube-vm/virtio"
	"kube-vm/vmm"
)

func TestAttachDevicesKeepsOrderAndSeparateNATIdentities(t *testing.T) {
	var calls []string
	cfg := &vmm.Config{}
	attach := func(cfg *vmm.Config, uid string, nic virtio.NetworkConfig) (Config, error) {
		tap, nat, vhost := nic.Tap, nic.NAT, nic.Vhost
		calls = append(calls, uid+":"+tap)
		backend, peer := net.Pipe()
		t.Cleanup(func() { _ = backend.Close(); _ = peer.Close() })
		cfg.Devices = append(cfg.Devices, &virtio.NetDevice{Backend: backend, MAC: nic.MAC})
		mode := "tap"
		if nat {
			mode = "nat"
		}
		return Config{
			TapName: tap, NAT: nat, VhostNet: vhost,
			NATGuestIP: uid, NICs: []NICStatsSource{&countingBackend{name: tap, mode: mode}},
		}, nil
	}
	got, err := attachDevices(cfg, "vm", []virtio.NetworkConfig{
		{Tap: "tap0", MAC: "02:1A:2B:3C:4D:5E"}, {NAT: true}, {}, {Tap: "tap1"}, {NAT: true},
	}, attach)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"vm:tap0", "vm-nic-1:", "vm:tap1", "vm-nic-4:"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("backend calls: got %v, want %v", calls, want)
	}
	if len(cfg.Devices) != 4 || len(got.NICs) != 4 || len(got.Interfaces) != 4 ||
		got.TapName != "tap0" || got.NATGuestIP != "vm-nic-1" {
		t.Fatalf("unexpected attached interfaces: %+v, devices=%d", got, len(cfg.Devices))
	}
	if mac := cfg.Devices[0].(*virtio.NetDevice).MAC; mac != "02:1a:2b:3c:4d:5e" {
		t.Fatalf("attached MAC = %q", mac)
	}
}

func TestAttachDevicesRejectsInvalidInterfaceAndBackendError(t *testing.T) {
	for _, nic := range []virtio.NetworkConfig{
		{Tap: "tap0", NAT: true}, {Vhost: true}, {NAT: true, Vhost: true},
		{Tap: "tap0", MAC: "invalid"}, {MAC: "02:00:00:00:00:01"},
	} {
		cfg := &vmm.Config{}
		_, err := attachDevices(cfg, "vm", []virtio.NetworkConfig{nic}, func(*vmm.Config, string, virtio.NetworkConfig) (Config, error) {
			t.Fatal("invalid interface opened a backend")
			return Config{}, nil
		})
		if err == nil {
			t.Fatalf("accepted invalid NIC %+v", nic)
		}
		if _, err := attachDevices(&vmm.Config{}, "vm", []virtio.NetworkConfig{{Tap: "tap0"}, {Tap: "tap0"}}, func(*vmm.Config, string, virtio.NetworkConfig) (Config, error) {
			t.Fatal("duplicate TAP opened a backend")
			return Config{}, nil
		}); err == nil {
			t.Fatal("accepted duplicate TAP")
		}
	}
	if _, err := attachDevices(&vmm.Config{}, "vm", []virtio.NetworkConfig{{Tap: "tap0", MAC: "02:00:00:00:00:01"}, {NAT: true, MAC: "02:00:00:00:00:01"}}, func(*vmm.Config, string, virtio.NetworkConfig) (Config, error) {
		t.Fatal("duplicate MAC opened a backend")
		return Config{}, nil
	}); err == nil {
		t.Fatal("accepted duplicate MAC")
	}
	_, err := attachDevices(&vmm.Config{}, "vm", []virtio.NetworkConfig{{Tap: "tap0"}}, func(*vmm.Config, string, virtio.NetworkConfig) (Config, error) {
		return Config{}, errors.New("backend unavailable")
	})
	if err == nil || !strings.Contains(err.Error(), "interface 1: backend unavailable") {
		t.Fatalf("backend error: %v", err)
	}
}
