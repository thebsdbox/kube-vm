package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sharedconfig "kube-vm-builder/pkg/config"
)

func TestServeImageDirectoryPrecedence(t *testing.T) {
	base, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, ".output-config-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "config.json")
	for _, tc := range []struct {
		name, config, explicit, want string
	}{
		{"default", `{}`, "", sharedconfig.DefaultImageDir},
		{"shared", `{"kube_vm":{"image_dir":"/srv/disks"}}`, "", "/srv/disks"},
		{"managed", `{"layout":{"data_dir":"/var/lib/kube-vm"},"kube_vm":{"image_dir":"/var/lib/kube-vm/images"}}`, "", sharedconfig.DefaultImageDir},
		{"flag", `{"kube_vm":{"image_dir":"/srv/disks"}}`, "/srv/override", "/srv/override"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			root := newRoot()
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			// Stop before service startup, after configuration and flags apply.
			args := []string{"serve", "--config", path, "--http=", "--max-size=invalid"}
			if tc.explicit != "" {
				args = append(args, "--image-dir="+tc.explicit)
			}
			root.SetArgs(args)
			executeErr := root.Execute()
			if executeErr == nil || strings.Contains(executeErr.Error(), "configuration") {
				t.Fatalf("expected size rejection after configuration: %v", executeErr)
			}
			serve, _, err := root.Find([]string{"serve"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := serve.Flags().GetString("image-dir")
			if err != nil || got != tc.want {
				t.Fatalf("image directory: %q %v, want %q (command: %v)", got, err, tc.want, executeErr)
			}
		})
	}
}
