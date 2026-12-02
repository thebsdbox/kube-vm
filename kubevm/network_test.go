package kubevm

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/virtio"
	"kube-vm/vmm"
)

func TestFailedVMCreationClosesNetworkBackends(t *testing.T) {
	host, peer := net.Pipe()
	defer peer.Close()
	defer host.Close()
	_, err := newVMWithNetwork(vmm.Config{Devices: []virtio.DeviceConfig{&virtio.NetDevice{Backend: host}}})
	if err == nil {
		t.Fatal("VM without a loader started")
	}
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("network backend not released: %v", err)
	}
}

func TestNetworkInterfacesPayload(t *testing.T) {
	payload := map[string]any{"nics": []any{
		map[string]any{"tap": " tap0 ", "nat": false, "vhost": false, "mac": "02:1A:2B:3C:4D:5E"},
		map[string]any{"nat": true}, map[string]any{"tap": "tap1"}, map[string]any{},
	}}
	got, err := networkInterfaces(payload)
	if err != nil {
		t.Fatal(err)
	}
	want := []virtio.NetworkConfig{{Tap: "tap0", MAC: "02:1a:2b:3c:4d:5e"}, {NAT: true}, {Tap: "tap1"}, {}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("interfaces = %+v, want %+v", got, want)
	}
	if legacy, err := networkInterfaces(map[string]any{"tap": "tap0"}); err != nil || legacy != nil {
		t.Fatalf("legacy payload changed: %+v, %v", legacy, err)
	}
	if empty, err := networkInterfaces(map[string]any{"nics": []any{}}); err != nil || empty == nil {
		t.Fatalf("empty explicit NIC list: %+v, %v", empty, err)
	}
}

func TestNetworkInterfacesSwitchOption(t *testing.T) {
	got, err := networkInterfaces(map[string]any{"nics": []any{map[string]any{
		"tap": "tap0", "mac": "02:00:00:00:00:01", "switch": true,
	}}})
	if err != nil || len(got) != 1 || !got[0].Switch {
		t.Fatalf("switch NIC = %+v, %v", got, err)
	}
	if _, err := networkInterfaces(map[string]any{"nics": []any{map[string]any{"switch": "true"}}}); err == nil {
		t.Fatal("accepted non-boolean switch selection")
	}
}

func TestNetworkInterfacesRejectsInvalidRows(t *testing.T) {
	for _, row := range []any{
		nil, map[string]any{"nat": "true"}, map[string]any{"tap": 42},
		map[string]any{"vhost": 1}, map[string]any{"vhost": true},
		map[string]any{"tap": "tap0", "nat": true},
		map[string]any{"tap": "tap0", "mac": 42}, map[string]any{"nat": true, "mac": "ff:ff:ff:ff:ff:ff"},
	} {
		if _, err := networkInterfaces(map[string]any{"nics": []any{row}}); err == nil {
			t.Fatalf("accepted invalid NIC: %+v", row)
		}
	}
	if _, err := networkInterfaces(map[string]any{"nics": []any{map[string]any{"tap": "tap0"}, map[string]any{"tap": "tap0"}}}); err == nil {
		t.Fatal("accepted duplicate TAP")
	}
	if _, err := networkInterfaces(map[string]any{"nics": "tap0"}); err == nil {
		t.Fatal("accepted non-array NICs")
	}
}

func TestStartRejectsInvalidLegacyMAC(t *testing.T) {
	var server vmServer
	for _, mac := range []any{42, "ff:ff:ff:ff:ff:ff"} {
		if _, err := server.Start("vm", map[string]any{"mac": mac, "nat": true}); err == nil {
			t.Fatalf("accepted legacy MAC %v", mac)
		}
	}
}

func TestNetworkInterfaceDetailsPreserveConfigurationAndNATAddress(t *testing.T) {
	details := vmDetailsFromSnapshot(vmStats{
		NetworkInterfaces: []control.VMNetworkInterface{
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap0", MAC: "02:00:00:00:00:01"}},
			{NetworkConfig: virtio.NetworkConfig{Tap: "nat-tap", NAT: true}, NATGuestIP: "10.249.0.2"},
		},
		NICs: []nicStats{{Name: "tap0"}, {Name: "nat-tap"}},
	})
	b, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"network_interfaces":[{"tap":"tap0","nat":false,"vhost":false,"mac":"02:00:00:00:00:01"},{"tap":"nat-tap","nat":true,"vhost":false,"nat_guest_ip":"10.249.0.2"}]`) ||
		!strings.Contains(string(b), `"nics":[`) {
		t.Fatalf("network details differ from UI contract: %s", b)
	}
}
