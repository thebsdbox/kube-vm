package protocol

import "testing"

func TestCanonicalSocketPaths(t *testing.T) {
	if DefaultControlSocket != "/run/kube-vm/control.sock" {
		t.Fatalf("control socket = %q", DefaultControlSocket)
	}
	if DefaultBuilderSocket != "/run/kube-vm-builder/builder.sock" {
		t.Fatalf("builder socket = %q", DefaultBuilderSocket)
	}
	if DefaultSocket != DefaultBuilderSocket {
		t.Fatalf("protocol default = %q, want %q", DefaultSocket, DefaultBuilderSocket)
	}
}
