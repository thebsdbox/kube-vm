//go:build linux

package vmm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/virtio"
	"kube-vm/virtio/mmio"
)

func TestGrowCOWDiskUpdatesCapacityAndRejectsUnsafeStates(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.img")
	if err := os.WriteFile(basePath, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	overlay, err := os.OpenFile(filepath.Join(dir, "vm.overlay"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer overlay.Close()
	storage, err := virtio.OpenCOWStorage(&virtio.FileStorage{File: base}, overlay)
	if err != nil {
		t.Fatal(err)
	}
	device := &virtio.BlockDevice{Storage: storage, ConfigChange: &virtio.BlockConfigChange{}, Metrics: virtio.NewBlockMetrics("disk", 4096, false)}

	vm := &VM{doneC: make(chan struct{})}
	if err := vm.GrowCOWDisk(device, 1<<20); err == nil {
		t.Fatal("unattached device accepted")
	}
	if size, _ := storage.Size(); size != 4096 {
		t.Fatalf("unattached device grew to %d bytes", size)
	}
	bus, err := mmio.NewBus([]virtio.DeviceConfig{*device}, mmio.Config{MemAt: func(uint64, int) ([]byte, error) { return nil, os.ErrInvalid }})
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	if err := vm.GrowCOWDisk(device, 2<<20); err != nil {
		t.Fatal(err)
	}
	if size, _ := storage.Size(); size != 2<<20 || device.Metrics.Snapshot().CapacityBytes != 2<<20 {
		t.Fatalf("size = %d, metrics capacity = %d; want %d", size, device.Metrics.Snapshot().CapacityBytes, 2<<20)
	}
	if err := vm.GrowCOWDisk(device, 1<<20); err == nil {
		t.Fatal("disk shrink accepted")
	}
	if err := vm.GrowCOWDisk(&virtio.BlockDevice{Storage: &virtio.MemStorage{Bytes: make([]byte, 4096)}, ConfigChange: &virtio.BlockConfigChange{}}, 1<<20); err == nil {
		t.Fatal("non-CoW disk accepted")
	}
	readOnly := *device
	readOnly.ReadOnly = true
	if err := vm.GrowCOWDisk(&readOnly, 4<<20); err == nil {
		t.Fatal("read-only disk accepted")
	}

	paused := &VM{doneC: make(chan struct{})}
	if err := paused.Pause(); err != nil {
		t.Fatal(err)
	}
	if err := paused.GrowCOWDisk(device, 4<<20); err == nil {
		t.Fatal("paused VM disk grew")
	}
	closed := &VM{doneC: make(chan struct{})}
	close(closed.doneC)
	if err := closed.GrowCOWDisk(device, 4<<20); !errors.Is(err, ErrVMClosed) {
		t.Fatalf("closed VM error = %v", err)
	}
	if size, _ := storage.Size(); size != 2<<20 {
		t.Fatalf("rejected resizes changed size to %d", size)
	}
}
