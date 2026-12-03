package kubevm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
)

var _ control.DiskResizeHandler = (*vmServer)(nil)

func resizeTestBlocks(t *testing.T, uid string) []string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(root, "vms"))
	base := filepath.Join(root, "base.raw")
	if err := os.WriteFile(base, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(root, "seed.iso")
	if err := os.WriteFile(iso, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, _, err := vmconfig.PrepareAutoCOW(uid, []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{iso + ":ro"}, blocks...)
}

func cowSize(t *testing.T, spec string) int64 {
	t.Helper()
	basePath, overlayPath, ok := vmconfig.ParseCOWBlockSpec(spec)
	if !ok {
		t.Fatalf("not a CoW spec: %q", spec)
	}
	base, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	overlay, err := os.OpenFile(overlayPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer overlay.Close()
	storage, err := virtio.OpenCOWStorage(&virtio.FileStorage{File: base}, overlay)
	if err != nil {
		t.Fatal(err)
	}
	size, err := storage.Size()
	if err != nil {
		t.Fatal(err)
	}
	return size
}

func TestResizeDiskGrowsStoppedVMOverlay(t *testing.T) {
	blocks := resizeTestBlocks(t, "guest")
	done := make(chan struct{})
	close(done)
	c := &vmController{uid: "guest", block: blocks, runDone: done}
	s := &vmServer{vms: map[string]*vmController{"guest": c}}

	if _, err := s.ResizeDisk("guest", 0, 4<<20); err == nil || !strings.Contains(err.Error(), "not a writable copy-on-write") {
		t.Fatalf("read-only block accepted: %v", err)
	}
	result, err := s.ResizeDisk("guest", -1, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	if result.Disk != 1 || result.PreviousBytes != 1<<20 || result.SizeBytes != 4<<20 || result.Live {
		t.Fatalf("unexpected result %+v", result)
	}
	if got := cowSize(t, blocks[1]); got != 4<<20 {
		t.Fatalf("overlay size = %d, want %d", got, 4<<20)
	}
	if size, err := vmconfig.BlockSpecSize(c.block[1]); err != nil || size != 4<<20 || result.Block != c.block[1] {
		t.Fatalf("recorded spec %q size = %d, %v", c.block[1], size, err)
	}
	if _, err := s.ResizeDisk("guest", 1, 2<<20); err == nil || !strings.Contains(err.Error(), "shrink") {
		t.Fatalf("shrink accepted: %v", err)
	}
	if _, err := s.ResizeDisk("guest", 5, 8<<20); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("out-of-range block accepted: %v", err)
	}
	if _, err := s.ResizeDisk("missing", -1, 8<<20); err == nil {
		t.Fatal("unknown VM accepted")
	}

	other := &vmController{uid: "other", block: []string{c.block[1]}, vm: &vmm.VM{}}
	s.vms["other"] = other
	if _, err := s.ResizeDisk("guest", 1, 8<<20); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("overlay shared with a running VM was resized: %v", err)
	}
	delete(s.vms, "other")
	s.starting = map[string]bool{"another": true}
	if _, err := s.ResizeDisk("guest", 1, 8<<20); err == nil || !strings.Contains(err.Error(), "starting") {
		t.Fatalf("resize raced an in-flight start: %v", err)
	}
	if got := cowSize(t, blocks[1]); got != 4<<20 {
		t.Fatalf("rejected resizes changed the overlay to %d bytes", got)
	}
}

func TestResizeDiskGrowsRunningVMLive(t *testing.T) {
	blocks := resizeTestBlocks(t, "guest")
	device := &virtio.BlockDevice{Storage: &virtio.MemStorage{Bytes: make([]byte, 1<<20)}}
	c := &vmController{uid: "guest", block: blocks, vm: &vmm.VM{}, blockDevices: []*virtio.BlockDevice{nil, device}}
	s := &vmServer{vms: map[string]*vmController{"guest": c}}
	var notifyErr error
	var grown int64
	original := growRunningDisk
	t.Cleanup(func() { growRunningDisk = original })
	growRunningDisk = func(_ *vmm.VM, got *virtio.BlockDevice, size int64) error {
		if got != device {
			t.Fatal("resized the wrong device")
		}
		grown = size
		device.Storage = &virtio.MemStorage{Bytes: make([]byte, size)}
		return notifyErr
	}

	result, err := s.ResizeDisk("guest", -1, 3<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Live || result.Disk != 1 || result.PreviousBytes != 1<<20 || grown != 3<<20 {
		t.Fatalf("unexpected result %+v (grown %d)", result, grown)
	}
	if size, _ := vmconfig.BlockSpecSize(c.block[1]); size != 3<<20 {
		t.Fatalf("running spec not updated: %q", c.block[1])
	}

	notifyErr = errors.New("bus closed")
	if _, err := s.ResizeDisk("guest", 1, 5<<20); err == nil || !strings.Contains(err.Error(), "not notified") {
		t.Fatalf("notification failure hidden: %v", err)
	}
	if size, _ := vmconfig.BlockSpecSize(c.block[1]); size != 5<<20 {
		t.Fatalf("grown overlay not recorded after notification failure: %q", c.block[1])
	}

	c.blockDevices = nil
	if _, err := s.ResizeDisk("guest", 1, 6<<20); err == nil || !strings.Contains(err.Error(), "not attached") {
		t.Fatalf("missing device accepted: %v", err)
	}
	c.shuttingDown = true
	if _, err := s.ResizeDisk("guest", 1, 6<<20); err == nil || !strings.Contains(err.Error(), "stopping") {
		t.Fatalf("stopping VM accepted: %v", err)
	}
}

func TestStartValidatesDiskSize(t *testing.T) {
	s := &vmServer{}
	for name, payload := range map[string]map[string]any{
		"invalid":  {"disk_size": "ten gigs"},
		"snapshot": {"disk_size": "10G", "snapshot": "missing.vm"},
		"no cow":   {"disk_size": "10G", "block": []string{"mem:4096"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Start("guest", payload); err == nil || !strings.Contains(err.Error(), "disk_size") {
				t.Fatalf("Start error = %v", err)
			}
		})
	}
}
