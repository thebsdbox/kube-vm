package vmconfig

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func autoCOWTestStorage(t *testing.T) (string, string) {
	t.Helper()
	old := configuredStorage
	root := t.TempDir()
	configuredStorage.vm = filepath.Join(root, "vms")
	t.Cleanup(func() { configuredStorage = old })
	base := filepath.Join(root, "base image.raw")
	if err := os.WriteFile(base, bytes.Repeat([]byte("base"), 1024), 0o400); err != nil {
		t.Fatal(err)
	}
	return base, configuredStorage.vm
}

func TestAutoCOWEnabledValidation(t *testing.T) {
	for _, payload := range []map[string]any{
		{}, {"auto_cow": false, "snapshot": "saved"},
		{"auto_cow": true, "base_disk": "base.raw"},
		{"auto_cow": true, "cow_base": "/base.raw"},
		{"auto_cow": true, "block": []string{"/base.raw"}},
		{"auto_cow": true, "block": []any{"/base.raw"}},
		{"auto_cow": true, "block": "/base.raw"},
	} {
		enabled, err := AutoCOWEnabled(payload)
		if err != nil || enabled != (payload["auto_cow"] == true) {
			t.Fatalf("payload %#v: enabled=%t err=%v", payload, enabled, err)
		}
	}
	for _, payload := range []map[string]any{
		{"auto_cow": "true"}, {"auto_cow": nil}, {"auto_cow": 1},
		{"auto_cow": true}, {"auto_cow": true, "block": []string{" "}},
		{"auto_cow": true, "base_disk": "base.raw", "snapshot": "saved"},
	} {
		if _, err := AutoCOWEnabled(payload); err == nil {
			t.Fatalf("accepted invalid request %#v", payload)
		}
	}
}

func TestPrepareAutoCOWPrivatePathsAndPreservedDevices(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	before, _ := os.ReadFile(base)
	manual := "cow:/manual.img?overlay=/manual.overlay"
	specs := []string{base, base + ":ro", "mem:4096", "https://example.test/disk", manual, base}
	converted, cleanup, err := PrepareAutoCOW("vm1", specs, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{1, 2, 3, 4} {
		if converted[index] != specs[index] {
			t.Fatalf("changed preserved device %d: %s", index, converted[index])
		}
	}
	var overlays []string
	for _, index := range []int{0, 5} {
		u, err := url.Parse(converted[index])
		if err != nil || u.Scheme != "cow" || u.Path != base {
			t.Fatalf("unexpected specification %q: %v", converted[index], err)
		}
		overlay := u.Query().Get("overlay")
		overlays = append(overlays, overlay)
		info, err := os.Stat(overlay)
		if err != nil || info.Mode().Perm() != 0o600 || filepath.Dir(overlay) != filepath.Join(root, "vm1") {
			t.Fatalf("overlay must be private and VM-local: %s %v", overlay, err)
		}
	}
	if overlays[0] == overlays[1] || !reflect.DeepEqual(specs, []string{base, base + ":ro", "mem:4096", "https://example.test/disk", manual, base}) {
		t.Fatal("overlays collided or input specs were changed")
	}
	info, err := os.Stat(filepath.Join(root, "vm1"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("VM directory must be private: %v", err)
	}
	cleanup()
	if _, err := os.Stat(filepath.Join(root, "vm1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new storage not cleaned up: %v", err)
	}
	after, _ := os.ReadFile(base)
	if !bytes.Equal(before, after) {
		t.Fatal("automatic CoW altered the base")
	}
}

func TestPrepareAutoCOWReusesButNeverDeletesExistingOverlay(t *testing.T) {
	base, _ := autoCOWTestStorage(t)
	first, _, err := PrepareAutoCOW("vm1", []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(first[0])
	overlay := u.Query().Get("overlay")
	contents := []byte("retained disk history")
	if err := os.WriteFile(overlay, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	second, cleanup, err := PrepareAutoCOW("vm1", []string{base}, false)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("overlay not reused: %v", err)
	}
	cleanup()
	got, err := os.ReadFile(overlay)
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("existing overlay removed or changed: %v", err)
	}
	fresh, cleanup, err := PrepareAutoCOW("vm1", []string{base}, true)
	if err != nil {
		t.Fatalf("provisioned relaunch rejected: %v", err)
	}
	u, _ = url.Parse(fresh[0])
	next := u.Query().Get("overlay")
	if next == overlay || filepath.Dir(next) != filepath.Dir(overlay) {
		t.Fatalf("provisioning reused an existing overlay: %s", next)
	}
	if _, err := os.Lstat(next); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provisioning target was precreated: %v", err)
	}
	cleanup()
	got, err = os.ReadFile(overlay)
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("provisioning changed the existing overlay: %v", err)
	}
}

func TestPrepareAutoCOWProvisioningLeavesOverlayAbsent(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	specs, cleanup, err := PrepareAutoCOW("vm1", []string{base}, true)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(specs[0])
	if _, err := os.Lstat(u.Query().Get("overlay")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provisioning target was precreated: %v", err)
	}
	cleanup()
	if _, err := os.Lstat(filepath.Join(root, "vm1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory not cleaned: %v", err)
	}
}

func TestPrepareAutoCOWRejectsUnsafeStorage(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	if _, _, err := PrepareAutoCOW("../escape", []string{base}, false); err == nil {
		t.Fatal("accepted unsafe UID")
	}
	if err := os.MkdirAll(filepath.Join(root, "vm1"), 0o700); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(root, "vm1", autoCOWOverlayName(0, base))
	if err := os.Symlink(base, overlay); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PrepareAutoCOW("vm1", []string{base}, false); err == nil {
		t.Fatal("accepted overlay symlink")
	}
	if err := os.Remove(overlay); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(base, overlay); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PrepareAutoCOW("vm1", []string{base}, false); err == nil {
		t.Fatal("accepted base/overlay hard-link alias")
	}
}

func TestPrepareAutoCOWExplainsBlockedStorageDirectory(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(root, "vm1")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := PrepareAutoCOW("vm1", []string{base}, true)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q already exists but is not a real directory; remove it or choose another VM uid", blocked)) {
		t.Fatalf("PrepareAutoCOW error = %v", err)
	}
	if info, statErr := os.Lstat(blocked); statErr != nil || !info.Mode().IsRegular() {
		t.Fatalf("blocking file was changed: %v", statErr)
	}
}

func TestPrepareAutoCOWRollbackPreservesExistingStorage(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	directory := filepath.Join(root, "vm1")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	// The first candidate allocates a new file, but the second must fail
	// without deleting the conflicting link or leaving that new file behind.
	conflict := filepath.Join(directory, autoCOWOverlayName(1, base))
	if err := os.Symlink(base, conflict); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PrepareAutoCOW("vm1", []string{base, base}, false); err == nil {
		t.Fatal("accepted conflicting overlay")
	}
	if _, err := os.Lstat(filepath.Join(directory, autoCOWOverlayName(0, base))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partially allocated overlay remained: %v", err)
	}
	if target, err := os.Readlink(conflict); err != nil || target != base {
		t.Fatalf("rollback changed existing storage: %q %v", target, err)
	}
}
