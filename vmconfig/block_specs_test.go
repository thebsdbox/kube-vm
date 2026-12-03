package vmconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/virtio"
)

func TestParseDiskSize(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]int64{
		"10G":        10 << 30,
		"10GiB":      10 << 30,
		"10gb":       10 << 30,
		" 1.5G ":     3 << 29,
		"512":        512,
		"4096B":      4096,
		"1T":         1 << 40,
		"1048576k":   1 << 30,
		"2M":         2 << 20,
		"1P":         1 << 50,
		"0.5K":       512,
		"1073741824": 1 << 30,
	} {
		got, err := ParseDiskSize(input)
		if err != nil || got != want {
			t.Errorf("ParseDiskSize(%q) = (%d, %v), want %d", input, got, err, want)
		}
	}
	for _, input := range []string{"", "0", "-1G", "G", "1i", "10X", "1e3", "0x10", "1.1.1G", "100", "2P", "0.3K"} {
		if got, err := ParseDiskSize(input); err == nil {
			t.Errorf("ParseDiskSize(%q) = %d, want error", input, got)
		}
	}
}

func TestSetBlockSpecSize(t *testing.T) {
	t.Parallel()
	spec, err := EncodeCOWBlockSpec("/base/disk.img", "/overlay/vm.overlay")
	if err != nil {
		t.Fatal(err)
	}
	sized, err := SetBlockSpecSize(spec, 10<<30)
	if err != nil {
		t.Fatal(err)
	}
	if want := "cow:/base/disk.img?overlay=%2Foverlay%2Fvm.overlay&size=10737418240"; sized != want {
		t.Fatalf("sized spec = %q, want %q", sized, want)
	}
	if resized, err := SetBlockSpecSize(sized, 20<<30); err != nil || !strings.HasSuffix(resized, "size=21474836480") {
		t.Fatalf("resized spec = (%q, %v)", resized, err)
	}
	if got, err := BlockSpecSize(sized); err != nil || got != 10<<30 {
		t.Fatalf("BlockSpecSize = (%d, %v)", got, err)
	}
	for _, plain := range []string{"/data/root.img", "/data/root.img:ro", "mem:4096", "https://example.com/disk.img"} {
		if _, err := SetBlockSpecSize(plain, 1<<30); err == nil {
			t.Errorf("SetBlockSpecSize(%q) succeeded", plain)
		}
	}
}

func TestBlockDeviceFromSpecGrowsCOWToMinimumSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	basePath, overlayPath := filepath.Join(dir, "disk.img"), filepath.Join(dir, "disk.overlay")
	if err := os.WriteFile(basePath, bytes.Repeat([]byte("A"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := EncodeCOWBlockSpec(basePath, overlayPath)
	if err != nil {
		t.Fatal(err)
	}
	open := func(size int64) (*virtio.BlockDevice, error) {
		t.Helper()
		sized, err := SetBlockSpecSize(spec, size)
		if err != nil {
			t.Fatal(err)
		}
		dev, err := blockDeviceFromSpec(sized, false)
		if err == nil {
			t.Cleanup(func() {
				cow := dev.Storage.(*virtio.COWStorage)
				cow.Overlay.Close()
				cow.Base.(*virtio.FileStorage).File.Close()
			})
		}
		return dev, err
	}
	dev, err := open(1 << 20)
	if err != nil {
		t.Fatalf("grow on open: %v", err)
	}
	if size, _ := dev.Storage.Size(); size != 1<<20 {
		t.Fatalf("size = %d, want %d", size, 1<<20)
	}
	if got := dev.Metrics.Snapshot().CapacityBytes; got != 1<<20 {
		t.Fatalf("metrics capacity = %d", got)
	}
	// A smaller minimum keeps the larger persisted size.
	dev, err = open(8192)
	if err != nil {
		t.Fatal(err)
	}
	if size, _ := dev.Storage.Size(); size != 1<<20 {
		t.Fatalf("relaunch size = %d, want persisted %d", size, 1<<20)
	}
	if _, err := blockDeviceFromSpec(basePath+"?overlay="+overlayPath+"&size=2048", false); err == nil {
		t.Fatal("size below the base image succeeded")
	}
	if _, err := blockDeviceFromSpec(basePath+"?size=8192", false); err == nil {
		t.Fatal("size= without an overlay succeeded")
	}
}

func TestApplyDiskSizeTargetsRootCOWBlock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBE_VM_BASE_DISK_DIR", dir)
	if err := ConfigureStorage("", "", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ConfigureStorage("", "", "") })
	root := filepath.Join(dir, "root.img")
	data := filepath.Join(dir, "data.img")
	for _, path := range []string{root, data} {
		if err := os.WriteFile(path, make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rootSpec, err := EncodeCOWBlockSpec(root, filepath.Join(dir, "root.overlay"))
	if err != nil {
		t.Fatal(err)
	}
	dataSpec, err := EncodeCOWBlockSpec(data, filepath.Join(dir, "data.overlay"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := []string{"mem:4096", dataSpec, rootSpec}
	got, err := ApplyDiskSize(blocks, "root.img", 10<<30)
	if err != nil {
		t.Fatal(err)
	}
	if size, _ := BlockSpecSize(got[2]); size != 10<<30 || got[1] != dataSpec || blocks[2] != rootSpec {
		t.Fatalf("disk size applied to the wrong block: %q", got)
	}
	if _, err := ApplyDiskSize(blocks, "", 10<<30); err == nil {
		t.Fatal("ambiguous CoW blocks accepted without a base disk")
	}
	got, err = ApplyDiskSize([]string{"mem:4096", rootSpec}, "", 10<<30)
	if err != nil {
		t.Fatal(err)
	}
	if size, _ := BlockSpecSize(got[1]); size != 10<<30 {
		t.Fatalf("only CoW block not sized: %q", got)
	}
	if _, err := ApplyDiskSize([]string{"mem:4096", rootSpec + ":ro"}, "", 10<<30); err == nil {
		t.Fatal("read-only block accepted")
	}
}
