//go:build linux

package nat

import (
	"net"
	"testing"
)

func mustCIDR(t *testing.T, s string) *net.IPNet {
	t.Helper()
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatal(err)
	}
	n.IP = ip
	return n
}

func TestAllocateSubnetSkipsSubnetsInUse(t *testing.T) {
	first, err := allocateSubnet("local", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A second VM with the same identity must not reuse the first VM's gateway.
	second, err := allocateSubnet("local", []*net.IPNet{mustCIDR(t, first.GatewayIP+"/30")})
	if err != nil {
		t.Fatal(err)
	}
	if second.SubnetCIDR == first.SubnetCIDR {
		t.Fatalf("allocated in-use subnet %s twice", first.SubnetCIDR)
	}
	again, err := allocateSubnet("local", nil)
	if err != nil || again != first {
		t.Fatalf("free preferred subnet not reused: got %+v, want %+v (err %v)", again, first, err)
	}
}

func TestAllocateSubnetSkipsOverlappingHostNetwork(t *testing.T) {
	first, err := allocateSubnet("vm-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, host, _ := net.ParseCIDR(first.SubnetCIDR)
	host = &net.IPNet{IP: host.IP, Mask: net.CIDRMask(24, 32)}
	got, err := allocateSubnet("vm-a", []*net.IPNet{host})
	if err != nil {
		t.Fatal(err)
	}
	_, gotNet, _ := net.ParseCIDR(got.SubnetCIDR)
	if host.Contains(gotNet.IP) {
		t.Fatalf("allocated %s inside host network %s", got.SubnetCIDR, host)
	}
}

func TestAllocateSubnetExhausted(t *testing.T) {
	if _, err := allocateSubnet("vm", []*net.IPNet{mustCIDR(t, "10.249.0.0/16")}); err == nil {
		t.Fatal("expected exhaustion error")
	}
}
