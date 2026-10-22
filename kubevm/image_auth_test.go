package kubevm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/pkg/imageauth"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
	"kube-vm/vmnet"
)

func TestSignaturePolicyCannotBeDowngradedByStartPayloadOrLocalCLI(t *testing.T) {
	dir := t.TempDir()
	private, public, base, kernel := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "base"), filepath.Join(dir, "kernel")
	if err := imageauth.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(base, []byte("unsigned"), 0600)
	os.WriteFile(kernel, []byte("fixture"), 0600)
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "true")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", public)
	t.Setenv("KUBEVM_ALLOW_UNSIGNED_SNAPSHOTS", "false")
	for _, payload := range []map[string]any{
		{"kernel": kernel, "block": []string{base + ":ro"}, "require_signatures": false, "trusted_keys": []string{public}},
		{"kernel": kernel, "block": []string{"cow:" + base + "?overlay=" + filepath.Join(dir, "overlay")}, "verification_required": false},
		{"snapshot": "does-not-exist", "allow_unsigned_snapshots": true},
	} {
		s := &vmServer{ctx: context.Background()}
		if _, err := s.Start("signed-policy-test", payload); err == nil {
			t.Fatal("request downgraded operator policy")
		}
		if len(s.vms) != 0 || len(s.starting) != 0 {
			t.Fatal("failed start retained state")
		}
	}
	err := runLocalVM(context.Background(), Options{KernelPath: kernel, BlockSpecs: []string{base + ":ro"}})
	if err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("direct boot bypass: %v", err)
	}
}

func TestNonProvisionedStartupAlsoOwnsStorageCleanup(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "storage"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, cleanup, err := buildStartConfig(vmconfig.Options{}, false, func(opts vmconfig.Options) (vmm.Config, vmnet.Config, error) {
		opts.OnBlockDevice(&virtio.BlockDevice{Storage: &virtio.FileStorage{File: file}})
		return vmm.Config{}, vmnet.Config{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	cleanup()
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("non-provisioned storage leaked: %v", err)
	}
}

func TestVerifiedNormalStartupClosesSealedHandles(t *testing.T) {
	dir := t.TempDir()
	private, public := filepath.Join(dir, "private"), filepath.Join(dir, "public")
	base, kernel := filepath.Join(dir, "base"), filepath.Join(dir, "kernel")
	if err := imageauth.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{base, kernel} {
		if err := os.WriteFile(path, make([]byte, 8192), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := imageauth.Sign(base, private); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "true")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", public)
	for _, cow := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			spec := base + ":ro"
			if cow {
				var err error
				spec, err = vmconfig.EncodeCOWBlockSpec(base, filepath.Join(t.TempDir(), "overlay"))
				if err != nil {
					t.Fatal(err)
				}
			}
			blocks := []string{spec}
			if fail {
				blocks = append(blocks, "mem:8192")
			}
			var sealed, overlay *os.File
			opts := vmconfig.Options{KernelPath: kernel, BlockSpecs: blocks,
				OnBlockDevice: func(d *virtio.BlockDevice) {
					switch s := d.Storage.(type) {
					case *virtio.FileStorage:
						sealed = s.File
					case *virtio.COWStorage:
						sealed = s.Base.(*virtio.FileStorage).File
						overlay = s.Overlay
					}
				},
			}
			_, _, cleanup, err := buildStartConfig(opts, false, vmconfig.Build)
			if (err != nil) != fail {
				t.Fatalf("cow=%t fail=%t: %v", cow, fail, err)
			}
			if sealed == nil {
				t.Fatal("no sealed handle captured")
			}
			if !fail {
				controller := &vmController{closeDisks: cleanup}
				if err := controller.Shutdown(); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []*os.File{sealed, overlay} {
				if f != nil {
					if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
						t.Fatalf("cow=%t fail=%t: handle leaked: %v", cow, fail, err)
					}
				}
			}
			cleanup()
		}
	}
}
