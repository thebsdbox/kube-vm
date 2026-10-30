package vmconfig

import (
	"strings"
	"testing"
)

func TestVSockSocketPath(t *testing.T) {
	first := VSockSocketPath("/run/kube-vm/control.sock", "vm1")
	if !strings.HasPrefix(first, "/run/kube-vm/control.sock.vsock-") {
		t.Fatalf("unexpected socket path %q", first)
	}
	if first == VSockSocketPath("/run/kube-vm/control.sock", "vm2") {
		t.Fatal("distinct VMs must not share a socket")
	}
	if first != VSockSocketPath("/run/kube-vm/control.sock", "vm1") {
		t.Fatal("socket path must be stable")
	}
}
