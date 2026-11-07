//go:build linux && amd64

package vmm

import (
	"bytes"
	"testing"
	"unsafe"

	"kube-vm/kvm"
	"kube-vm/virtio"
	"kube-vm/vmm/arch"

	"golang.org/x/sys/unix"
)

type balloonTestLoader struct{}

func (balloonTestLoader) LoadMemory(VMInfo, []byte) error                   { return nil }
func (balloonTestLoader) LoadVCPU(VMInfo, int, *kvm.Regs, *kvm.Sregs) error { return nil }

func TestBalloonDiscardsMappedPagesAndRejectsInvalidAddresses(t *testing.T) {
	mem, err := unix.Mmap(-1, 0, 4*virtio.BalloonPageSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Munmap(mem)
	copy(mem, bytes.Repeat([]byte{0x5a}, len(mem)))
	residency := func() []byte {
		t.Helper()
		pages := make([]byte, len(mem)/virtio.BalloonPageSize)
		_, _, errno := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&mem[0])), uintptr(len(mem)), uintptr(unsafe.Pointer(&pages[0])))
		if errno != 0 {
			t.Fatal(errno)
		}
		return pages
	}
	if pages := residency(); pages[1]&1 == 0 {
		t.Fatal("test page was not physically backed before inflation")
	}
	vm := &VM{mem: mem, doneC: make(chan struct{})}
	if err := vm.discardBalloonPages(virtio.BalloonPageSize, virtio.BalloonPageSize); err != nil {
		t.Fatal(err)
	}
	if pages := residency(); pages[1]&1 != 0 || pages[0]&1 == 0 || pages[2]&1 == 0 {
		t.Fatalf("balloon did not release only the surrendered physical page: %v", pages)
	}
	if mem[0] != 0x5a || mem[virtio.BalloonPageSize] != 0 || mem[2*virtio.BalloonPageSize] != 0x5a {
		t.Fatal("discard changed unrelated guest pages")
	}
	for _, addr := range []uint64{1, uint64(len(mem)), arch.MMIOHoleAddr, ^uint64(0) - 4095} {
		if err := vm.discardBalloonPages(addr, virtio.BalloonPageSize); err == nil {
			t.Fatalf("invalid balloon GPA %#x accepted", addr)
		}
	}
	if err := vm.discardBalloonPages(0, 1); err == nil {
		t.Fatal("partial host page discarded")
	}
}

func TestBalloonOptInConfigAndTargetGuards(t *testing.T) {
	cfg := Config{MemSize: 512 << 20, MemoryBalancing: true}.withDefaults()
	if cfg.MemoryMin != 256<<20 {
		t.Fatal("default memory floor is not half the configured RAM")
	}
	cfg.Loader = balloonTestLoader{}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	for _, minimum := range []int{-1, 513 << 20, (256 << 20) + 1} {
		invalid := cfg
		invalid.MemoryMin = minimum
		if err := invalid.validate(); err == nil {
			t.Fatalf("invalid floor %d accepted", minimum)
		}
	}
	cfg.MemoryBalancing = false
	if err := cfg.validate(); err == nil {
		t.Fatal("floor accepted without opt-in")
	}
	vm := &VM{doneC: make(chan struct{})}
	if vm.MemoryBalloon().Enabled || vm.SetMemoryTarget(128<<20) == nil {
		t.Fatal("disabled balloon accepted target")
	}
	vm.balloon = &virtio.BalloonDevice{}
	vm.paused = true
	if err := vm.SetMemoryTarget(128 << 20); err == nil {
		t.Fatal("paused VM accepted target")
	}
}
