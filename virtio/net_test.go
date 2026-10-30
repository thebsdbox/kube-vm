package virtio

import (
	"bytes"
	"net"
	"testing"
)

func TestNetDeviceOptionalMAC(t *testing.T) {
	for _, tc := range []struct {
		name string
		mac  string
		want []byte
	}{
		{name: "guest selected"},
		{name: "configured", mac: "02:1A:2B:3C:4D:5E", want: []byte{2, 0x1a, 0x2b, 0x3c, 0x4d, 0x5e}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, peer := net.Pipe()
			defer backend.Close()
			defer peer.Close()
			device, err := (NetDevice{Backend: backend, MAC: tc.mac}).NewHandler()
			if err != nil {
				t.Fatal(err)
			}
			features := device.GetFeatures()
			if (features&netFMAC != 0) != (tc.want != nil) {
				t.Fatalf("MAC feature = %t", features&netFMAC != 0)
			}
			for _, off := range []int{0, 2, 5, 6} {
				buf := make([]byte, 6)
				if err := device.ReadConfig(buf, off); err != nil {
					t.Fatal(err)
				}
				expected := make([]byte, 6)
				if off < len(tc.want) {
					copy(expected, tc.want[off:])
				}
				if !bytes.Equal(buf, expected) {
					t.Fatalf("config at offset %d = %x, want %x", off, buf, expected)
				}
			}
		})
	}
}

func TestParseMACRejectsNonUnicastEthernet(t *testing.T) {
	for _, value := range []string{"bad", "ff:ff:ff:ff:ff:ff", "01:00:5e:00:00:01", "00:00:00:00:00:00", "02:00:00:00:00:00:00:01"} {
		if _, err := ParseMAC(value); err == nil {
			t.Errorf("accepted MAC %q", value)
		}
	}
	if mac, err := ParseMAC(""); err != nil || mac != nil {
		t.Fatalf("absent MAC: %v, %v", mac, err)
	}
}
