package config

import (
	"path/filepath"
	"testing"

	"kube-vm-builder/pkg/protocol"
)

func TestBootstrapSocketPathsWithCustomRuntime(t *testing.T) {
	o := bootstrapOptions(t)
	if err := Bootstrap(o); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(o.ConfigPath, true, false)
	if err != nil {
		t.Fatal(err)
	}
	wantControl := filepath.Join(o.RuntimeDir, filepath.Base(protocol.DefaultControlSocket))
	wantBuilder := filepath.Join(o.RuntimeDir+"-builder", filepath.Base(protocol.DefaultBuilderSocket))
	if cfg.KubeVM.Socket == nil || *cfg.KubeVM.Socket != wantControl {
		t.Fatalf("control socket = %v, want %q", cfg.KubeVM.Socket, wantControl)
	}
	if cfg.Builder.Socket == nil || *cfg.Builder.Socket != wantBuilder {
		t.Fatalf("builder socket = %v, want %q", cfg.Builder.Socket, wantBuilder)
	}
}
