package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
)

func TestSharedSocketConfiguration(t *testing.T) {
	base, _ := os.Getwd()
	for {
		if _, err := sharedconfig.Load(filepath.Join(base, ".missing-config-test"), false, false); err == nil {
			break
		}
		if filepath.Dir(base) == base {
			t.Fatal("no secure test directory")
		}
		base = filepath.Dir(base)
	}
	dir, err := os.MkdirTemp(base, ".config-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path, _ := filepath.Abs(filepath.Join(dir, "config.json"))
	if err := os.WriteFile(path, []byte(`{"kube_vm":{"socket":"/configured-vm.sock"},"builder":{"socket":"/configured-builder.sock","token":"not-used"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{false, true} {
		root := newRootCmd()
		cmd := &cobra.Command{Use: "config-test", RunE: func(*cobra.Command, []string) error {
			vm, builder := "/configured-vm.sock", "/configured-builder.sock"
			if explicit {
				vm, builder = "/explicit-vm.sock", "/explicit-builder.sock"
			}
			if socketPath != vm || builderSocket != builder {
				t.Fatalf("sockets %s, %s", socketPath, builderSocket)
			}
			return nil
		}}
		root.AddCommand(cmd)
		args := []string{"--config", path, "config-test"}
		if explicit {
			args = append(args, "--socket", "/explicit-vm.sock", "--builder-socket", "/explicit-builder.sock")
		}
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
	}
}
