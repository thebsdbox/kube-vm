package vmconfig

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
)

func TestManagedLegacyBaseDiskDiscovery(t *testing.T) {
	dir := t.TempDir()
	oldImages := filepath.Join(dir, "images")
	c := sharedconfig.Config{Layout: &sharedconfig.Layout{DataDir: dir}, KubeVM: sharedconfig.VM{ImageDir: &oldImages}}
	primary, legacy := c.ImageDirectories()
	t.Cleanup(func() { ConfigureStorage("", "", "") })
	if err := ConfigureStorage("", primary, "", legacy); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{primary, legacy} {
		if err := os.Mkdir(directory, 0755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"base", "base.manifest", "base.sig"} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte("disk or sidecar"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(directory, "incomplete"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(directory, "base"), filepath.Join(directory, "link")); err != nil {
			t.Fatal(err)
		}
	}
	files, err := ListBaseDisks("")
	if err != nil || len(files) != 2 {
		t.Fatalf("legacy managed discovery: %v %v", files, err)
	}
	for _, path := range files {
		if _, err := ResolveBaseDisk(path); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ResolveBaseDisk("base"); err != nil || got != filepath.Join(primary, "base") {
		t.Fatalf("canonical disk should win: %s %v", got, err)
	}
	if err := ConfigureStorage("", legacy, ""); err != nil {
		t.Fatal(err)
	}
	files, err = ListBaseDisks("")
	if err != nil || len(files) != 1 || files[0] != filepath.Join(legacy, "base") {
		t.Fatalf("custom directory broadened: %v %v", files, err)
	}
}

func TestConfiguredStoragePaths(t *testing.T) {
	dir := t.TempDir()
	vms, images, snapshots := filepath.Join(dir, "vms"), filepath.Join(dir, "images"), filepath.Join(dir, "snapshots")
	for _, p := range []string{vms, images, snapshots} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { ConfigureStorage("", "", "") })
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(dir, "legacy-vms"))
	t.Setenv("KUBE_VM_BASE_DISK_DIR", filepath.Join(dir, "legacy-images"))
	if err := ConfigureStorage(vms, images, snapshots); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(images, "base.img")
	if err := os.WriteFile(base, []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	disks, err := ListBaseDisks("")
	if err != nil || len(disks) != 1 || disks[0] != base {
		t.Fatalf("configured image discovery: %v %v", disks, err)
	}
	overlay, err := PrepareVMOverlayForBaseDisk("vm", "base.img")
	if err != nil || overlay != filepath.Join(vms, "vm", "base.img") {
		t.Fatalf("configured VM disks: %s %v", overlay, err)
	}
	for path, want := range map[string]string{"saved.state": filepath.Join(snapshots, "saved.state"), "/explicit.state": "/explicit.state", "": ""} {
		got, err := ResolveSnapshotPath(path)
		if err != nil || got != want {
			t.Fatalf("snapshot resolution: %s %v", got, err)
		}
	}
	if _, err := ResolveSnapshotPath("../escape.state"); err == nil {
		t.Fatal("snapshot traversal accepted")
	}
	if _, _, err := Build(Options{SnapshotPath: "missing.state"}); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot boot did not use configured directory: %v", err)
	}
	if err := ConfigureStorage("relative", images, snapshots); err == nil {
		t.Fatal("relative storage path accepted")
	}
	ConfigureStorage("", "", "")
	if effectiveBaseDiskDir() != filepath.Join(dir, "legacy-images") || effectiveVMDiskDir() != filepath.Join(dir, "legacy-vms") {
		t.Fatal("legacy environment defaults changed")
	}
	if got, _ := ResolveSnapshotPath("relative.state"); got != "relative.state" {
		t.Fatal("legacy snapshot paths changed")
	}
}
