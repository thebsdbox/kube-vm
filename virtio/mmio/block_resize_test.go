package mmio

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/virtio"
)

func TestBlockCapacityChangeRaisesConfigInterrupt(t *testing.T) {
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
	change := &virtio.BlockConfigChange{}
	b, err := NewBus([]virtio.DeviceConfig{virtio.BlockDevice{Storage: storage, ConfigChange: change}}, Config{
		MemAt: func(uint64, int) ([]byte, error) { return nil, os.ErrInvalid },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	read := func(off uint64, p []byte) {
		t.Helper()
		if _, err := b.HandleMMIO(b.dev[0].info.Addr+off, p, false); err != nil {
			t.Fatal(err)
		}
	}
	generation := make([]byte, 4)
	read(regConfigGeneration, generation)
	before := binary.LittleEndian.Uint32(generation)

	if err := storage.Grow(1 << 20); err != nil {
		t.Fatal(err)
	}
	if err := change.Notify(); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	status := make([]byte, 4)
	read(regInterruptStatus, status)
	if binary.LittleEndian.Uint32(status)&intStatusConfigChange == 0 {
		t.Fatal("capacity change did not set the config-change interrupt status")
	}
	read(regConfigGeneration, generation)
	if binary.LittleEndian.Uint32(generation) == before {
		t.Fatal("capacity change did not bump the config generation")
	}
	capacity := make([]byte, 8)
	read(regDeviceConfigStart, capacity)
	if got := binary.LittleEndian.Uint64(capacity); got != (1<<20)/512 {
		t.Fatalf("guest capacity = %d sectors, want %d", got, (1<<20)/512)
	}
}
