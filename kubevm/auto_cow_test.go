package kubevm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/pkg/diskimage"
	"kube-vm/vmconfig"
)

func TestNormalizeAutoCOWPayload(t *testing.T) {
	manual, err := vmconfig.EncodeCOWBlockSpec("/images/base image.raw", "/vms/manual overlay")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    map[string]any
	}{
		{
			name:    "custom base only",
			payload: map[string]any{"auto_cow": true, "cow_base": "/images/base image.raw"},
			want:    map[string]any{"auto_cow": true, "block": []string{"/images/base image.raw"}},
		},
		{
			name:    "trim custom base and blank overlay",
			payload: map[string]any{"auto_cow": true, "cow_base": " /images/base image.raw ", "cow_overlay": " "},
			want:    map[string]any{"auto_cow": true, "block": []string{"/images/base image.raw"}},
		},
		{
			name:    "preserve other blocks",
			payload: map[string]any{"auto_cow": true, "cow_base": "/images/base.raw", "block": []string{"mem:8192", "/installer.iso:ro"}},
			want:    map[string]any{"auto_cow": true, "block": []string{"mem:8192", "/installer.iso:ro", "/images/base.raw"}},
		},
		{
			name:    "manual pair with automatic option",
			payload: map[string]any{"auto_cow": true, "cow_base": " /images/base image.raw ", "cow_overlay": " /vms/manual overlay ", "block": []string{"mem:8192"}},
			want:    map[string]any{"auto_cow": true, "block": []string{"mem:8192", manual}},
		},
		{
			name:    "manual pair with automatic option disabled",
			payload: map[string]any{"auto_cow": false, "cow_base": "/images/base image.raw", "cow_overlay": "/vms/manual overlay"},
			want:    map[string]any{"auto_cow": false, "block": []string{manual}},
		},
		{
			name:    "selected catalog base remains reusable",
			payload: map[string]any{"auto_cow": true, "base_disk": "base.raw"},
			want:    map[string]any{"auto_cow": true, "base_disk": "base.raw"},
		},
		{
			name:    "raw blocks remain raw until launch",
			payload: map[string]any{"auto_cow": true, "block": []string{"/images/base.raw"}},
			want:    map[string]any{"auto_cow": true, "block": []string{"/images/base.raw"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := normalizeCOWPayload(tc.payload); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(tc.payload, tc.want) {
				t.Fatalf("normalized payload = %#v, want %#v", tc.payload, tc.want)
			}
			// Normalization must not append the same base again on reuse.
			if err := normalizeCOWPayload(tc.payload); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(tc.payload, tc.want) {
				t.Fatalf("normalization is not idempotent: %#v", tc.payload)
			}
		})
	}
}

func TestNormalizeAutoCOWPayloadRejectsInvalidRequests(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"disabled lone base", map[string]any{"auto_cow": false, "cow_base": "/base.raw"}},
		{"unchecked lone base", map[string]any{"cow_base": "/base.raw"}},
		{"string option", map[string]any{"auto_cow": "true", "cow_base": "/base.raw"}},
		{"numeric option", map[string]any{"auto_cow": 1, "cow_base": "/base.raw"}},
		{"null option", map[string]any{"auto_cow": nil, "cow_base": "/base.raw"}},
		{"object option", map[string]any{"auto_cow": map[string]any{}, "cow_base": "/base.raw"}},
		{"nonstring base", map[string]any{"auto_cow": true, "cow_base": true, "block": []string{"/base.raw"}}},
		{"nonstring overlay", map[string]any{"auto_cow": true, "cow_base": "/base.raw", "cow_overlay": 1}},
		{"snapshot", map[string]any{"auto_cow": true, "cow_base": "/base.raw", "snapshot": "/snapshot"}},
		{"no image", map[string]any{"auto_cow": true}},
		{"blank image", map[string]any{"auto_cow": true, "cow_base": " ", "block": []string{" "}}},
		{"overlay without base", map[string]any{"auto_cow": true, "cow_overlay": "/overlay"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := normalizeCOWPayload(tc.payload); err == nil {
				t.Fatalf("invalid payload accepted: %#v", tc.payload)
			}
		})
	}
}

func TestAutoCOWStartBuildFailureCleanup(t *testing.T) {
	for _, provisioned := range []bool{false, true} {
		name := "raw local image"
		if provisioned {
			name = "provisioned raw local image"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			vmDir := filepath.Join(dir, "vms")
			t.Setenv("KUBE_VM_VM_DIR", vmDir)
			// Deliberately keep this image outside the catalog: the legacy
			// catalog auto-overlay path must not make this test pass.
			t.Setenv("KUBE_VM_BASE_DISK_DIR", t.TempDir())
			base := filepath.Join(dir, "custom.raw")
			before := bytes.Repeat([]byte("unchanged base image\n"), 512)
			if err := os.WriteFile(base, before, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := vmconfig.ResolveBaseDisk(base); err == nil {
				t.Fatal("custom image unexpectedly belongs to the base disk catalog")
			}
			kernel := filepath.Join(dir, "missing-kernel")
			payload := map[string]any{"auto_cow": true, "block": []string{base}, "kernel": kernel}
			s := &vmServer{ctx: context.Background()}
			calls := 0
			var overlay string
			s.provisionDisk = func(gotBase, destination string, entries []diskimage.Entry) error {
				calls++
				if !provisioned {
					t.Fatal("ordinary launch invoked provisioning")
				}
				if gotBase != base || filepath.Dir(destination) != filepath.Join(vmDir, "auto-cow-test") {
					t.Fatalf("unexpected provisioning target: base=%q overlay=%q", gotBase, destination)
				}
				want := []diskimage.Entry{{Path: "/etc/test.conf", Data: []byte("test contents"), Mode: 0o600}}
				if !reflect.DeepEqual(entries, want) {
					t.Fatalf("provisioning entries = %#v, want %#v", entries, want)
				}
				if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("provisioning overlay must not be precreated: %v", err)
				}
				info, err := os.Stat(filepath.Dir(destination))
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0o700 {
					t.Fatalf("VM directory permissions = %o, want 700", info.Mode().Perm())
				}
				overlay = destination
				// No ext4 fixture is needed: Build reads the missing kernel
				// before opening disks, so a plain test file is sufficient.
				return os.WriteFile(destination, []byte("provisioned test file"), 0o600)
			}
			if provisioned {
				payload["provision"] = []diskimage.RequestEntry{{Path: "/etc/test.conf", Data: []byte("test contents")}}
			}
			_, err := s.Start("auto-cow-test", payload)
			if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), kernel) {
				t.Fatalf("expected missing-kernel Build failure before KVM startup, got %v", err)
			}
			if (provisioned && calls != 1) || (!provisioned && calls != 0) {
				t.Fatalf("provisioning calls = %d, provisioned = %v", calls, provisioned)
			}
			after, err := os.ReadFile(base)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("failed launch modified the base image")
			}
			if overlay != "" {
				if _, err := os.Lstat(overlay); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed launch retained provisioned overlay: %v", err)
				}
			}
			if _, err := os.Lstat(filepath.Join(vmDir, "auto-cow-test")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed launch retained private VM directory: %v", err)
			}
			remaining, err := os.ReadDir(vmDir)
			if err != nil {
				t.Fatalf("automatic CoW never created its storage root: %v", err)
			}
			if len(remaining) != 0 {
				t.Fatalf("failed launch retained storage: %v", remaining)
			}
			if len(s.vms) != 0 || len(s.starting) != 0 {
				t.Fatal("failed launch retained VM state or UID reservation")
			}
			release, err := s.reserveStart("auto-cow-test")
			if err != nil {
				t.Fatalf("failed launch prevented UID reuse: %v", err)
			}
			release()
			if !reflect.DeepEqual(payload["block"], []string{base}) || payload["auto_cow"] != true {
				t.Fatalf("launch changed the caller's reusable storage settings: %#v", payload)
			}
		})
	}
}
