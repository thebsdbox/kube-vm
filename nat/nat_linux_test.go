//go:build linux

package nat

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

// Run with a root-owned test process to exercise actual TAP and iptables
// lifetime. The child has a fresh network namespace, never the host firewall.
func TestNATLifecycle(t *testing.T) {
	const child = "KUBE_VM_TEST_NAT_NETNS"
	if os.Getenv(child) == "" {
		if os.Geteuid() != 0 {
			t.Skip("requires root, /dev/net/tun and iptables")
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestNATLifecycle$")
		cmd.SysProcAttr = &unix.SysProcAttr{Cloneflags: unix.CLONE_NEWNET}
		for _, bin := range []string{"ip", "iptables", "iptables-save"} {
			if _, err := exec.LookPath(bin); err != nil {
				t.Skip(err)
			}
		}
		if _, err := os.Stat("/dev/net/tun"); err != nil {
			t.Skip(err)
		}
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); errors.Is(err, unix.EPERM) {
			t.Skip("cannot create private network namespace")
		} else if err != nil {
			t.Fatalf("private namespace: %v\n%s", err, out)
		}
		return
	}
	parentNS, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(os.Getppid()), "ns/net"))
	if err != nil {
		t.Fatal(err)
	}
	if ns, err := os.Readlink("/proc/self/ns/net"); err != nil || ns == parentNS {
		t.Fatal("expected a private network namespace")
	}
	natLockPath = filepath.Join(t.TempDir(), "nat.lock")
	legacy := []string{"INPUT", "-i", "tap0", "-j", "DROP"}
	if err := runCmd("iptables", append([]string{"-A"}, legacy...)...); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{"tap0": true}
	for range 2 {
		n, cfg, err := OpenBackend("same-vm")
		if err != nil {
			t.Fatal(err)
		}
		if seen[cfg.TapName] {
			t.Fatalf("reused TAP with potentially stale rules: %s", cfg.TapName)
		}
		seen[cfg.TapName] = true
		if err := n.Close(); err != nil {
			t.Fatal(err)
		}
		if err := n.Close(); err != nil {
			t.Fatalf("second close: %v", err)
		}
		if _, err := net.InterfaceByName(cfg.TapName); err == nil {
			t.Fatalf("TAP survived close: %s", cfg.TapName)
		}
		out, err := exec.Command("iptables-save").Output()
		if err != nil || strings.Contains(string(out), cfg.TapName) {
			t.Fatalf("rules survived close: %s (%v)", out, err)
		}
	}
	if err := runCmd("iptables", append([]string{"-C"}, legacy...)...); err != nil {
		t.Fatal("unowned rule was removed:", err)
	}
}
