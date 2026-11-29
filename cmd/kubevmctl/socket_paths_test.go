package main

import (
	"testing"

	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
)

func TestSocketPathDefaultsAndOverrides(t *testing.T) {
	oldSocket, oldBuilder := socketPath, builderSocket
	t.Cleanup(func() { socketPath, builderSocket = oldSocket, oldBuilder })
	for _, env := range []string{"", "/custom/control.sock"} {
		t.Run("environment="+env, func(t *testing.T) {
			t.Setenv("KUBEVM_SOCKET", env)
			want := protocol.DefaultControlSocket
			if env != "" {
				want = env
			}
			if got := defaultSocketPath(); got != want {
				t.Fatalf("defaultSocketPath() = %q, want %q", got, want)
			}
			root := newRootCmd()
			if socketPath != want || builderSocket != protocol.DefaultBuilderSocket {
				t.Fatalf("default sockets = %q, %q", socketPath, builderSocket)
			}
			if err := root.ParseFlags([]string{"--socket", "/explicit/control.sock", "--builder-socket", "/explicit/builder.sock"}); err != nil {
				t.Fatal(err)
			}
			if socketPath != "/explicit/control.sock" || builderSocket != "/explicit/builder.sock" {
				t.Fatalf("explicit sockets = %q, %q", socketPath, builderSocket)
			}
		})
	}
}
