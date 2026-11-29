package kubevm

import (
	"testing"

	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
)

func TestDefaultOptionsControlSocket(t *testing.T) {
	if got := DefaultOptions().SocketPath; got != protocol.DefaultControlSocket {
		t.Fatalf("control socket = %q, want %q", got, protocol.DefaultControlSocket)
	}
}
