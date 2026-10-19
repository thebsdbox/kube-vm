//go:build linux && amd64

package vmm_test

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"testing"
	"time"

	"kube-vm/vmm"
)

func TestPausedRAMRunningGuestContinuation(t *testing.T) {
	if isGuest {
		t.Skip("host-only KVM RAM suspension test")
	}
	requireKVM(t)
	vm, err := vmm.New(vmm.Config{MemSize: vmm.MemSizeMin, Loader: checkpointLoopLoader{}})
	if err != nil {
		t.Fatal(err)
	}
	runCheckpointVM(t, vm)
	path := filepath.Join(t.TempDir(), "live.snap")
	capture := func() *vmm.VMSnapshot {
		t.Helper()
		if err := vm.SaveState(path); err != nil {
			t.Fatal(err)
		}
		s, err := vmm.ReadSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	waitForProgress := func(previous uint32) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for binary.LittleEndian.Uint32(capture().Mem[0x2000:]) == previous {
			if time.Now().After(deadline) {
				t.Fatal("guest failed to execute after Resume")
			}
		}
	}
	waitForProgress(0)
	for cycle := 0; cycle < 3; cycle++ {
		if err := vm.Pause(vmm.PauseOptions{ToDisk: true}); err != nil {
			t.Fatal(err)
		}
		paused := capture()
		if err := vm.Pause(vmm.PauseOptions{ToDisk: true}); err != nil {
			t.Fatal(err)
		}
		repeated := capture()
		if !bytes.Equal(paused.Mem, repeated.Mem) || paused.CPU[0].Hardware.Regs != repeated.CPU[0].Hardware.Regs {
			t.Fatal("spilled guest changed during repeated Pause/snapshot")
		}
		if paused.CPU[0].Hardware.Regs.RAX != 0x1234 {
			t.Fatal("CPU register sentinel changed")
		}
		if err := vm.Resume(); err != nil {
			t.Fatal(err)
		}
		waitForProgress(binary.LittleEndian.Uint32(paused.Mem[0x2000:]))
	}
	// Cleanup must close live vCPU workers while their RAM is still spilled.
	if err := vm.Pause(vmm.PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
}
