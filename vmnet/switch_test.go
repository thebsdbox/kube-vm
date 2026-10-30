package vmnet

import (
	"strings"
	"testing"

	"kube-vm/virtio"
	"kube-vm/vmm"
)

func TestSwitchRequiresConfiguredTAPAndGuestMAC(t *testing.T) {
	for _, nic := range []virtio.NetworkConfig{
		{Switch: true}, {NAT: true, Switch: true, MAC: "02:00:00:00:00:01"},
		{Tap: "tap0", Switch: true},
		{Tap: "tap0", Switch: true, MAC: "00:00:00:00:00:00"},
	} {
		if _, err := attachDevices(&vmm.Config{}, "guest", []virtio.NetworkConfig{nic}, nil); err == nil {
			t.Errorf("accepted switch NIC without valid TAP/MAC: %+v", nic)
		}
	}
	_, err := attachDevices(&vmm.Config{}, "guest", []virtio.NetworkConfig{
		{Tap: "tap0", Switch: true, MAC: "02:00:00:00:00:01"},
	}, func(cfg *vmm.Config, uid string, nic virtio.NetworkConfig) (Config, error) {
		if nic.Tap != "tap0" || nic.MAC != "02:00:00:00:00:01" || !nic.Switch {
			t.Errorf("invalid forwarded NIC: %+v", nic)
		}
		return Config{TapName: nic.Tap, NICs: []NICStatsSource{nil}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attachDevices(&vmm.Config{}, "guest", []virtio.NetworkConfig{{Tap: "tap0", Switch: true, MAC: "ff:ff:ff:ff:ff:ff"}}, nil); err == nil || !strings.Contains(err.Error(), "MAC") {
		t.Fatalf("invalid MAC: %v", err)
	}
}
