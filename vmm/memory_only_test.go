//go:build linux && amd64

package vmm

import (
	"os"
	"strings"
	"testing"
)

func TestSensitiveMemoryBlocksPersistence(t *testing.T) {
	m := ramTestVM(t)
	m.memoryOnly = true
	if err := m.Pause(PauseOptions{ToDisk: true}); err == nil {
		t.Fatal("sensitive RAM spilled to disk")
	}
	if m.ramFile != nil || m.ramRelease != nil {
		t.Fatal("failed sensitive spill created RAM storage or held the I/O gate")
	}
	if _, err := m.SpillPausedRAM(); err == nil {
		t.Fatal("idle spill bypassed memory protection")
	}
	if _, err := m.captureSnapshot(t.TempDir()); err == nil {
		t.Fatal("snapshot bypassed memory protection")
	}
	if _, err := m.snapshotRAM(); err == nil {
		t.Fatal("RAM snapshot bypassed memory protection")
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(); err != nil {
		t.Fatal("memory-only pause failed:", err)
	}
	if !m.memoryOnly {
		t.Fatal("resume cleared memory protection")
	}
}

func TestProtectMemory(t *testing.T) {
	m := ramTestVM(t)
	swaps, err := os.ReadFile("/proc/swaps")
	if err != nil {
		t.Fatal(err)
	}
	err = m.ProtectMemory()
	if len(strings.Fields(string(swaps))) != 5 {
		if err == nil || m.memoryOnly {
			t.Fatal("protection accepted host swap")
		}
		return
	}
	if err != nil || !m.memoryOnly {
		t.Fatalf("protection=%v err=%v", m.memoryOnly, err)
	}
	if err := m.ProtectMemory(); err != nil {
		t.Fatal("protection is not idempotent:", err)
	}
}

func TestProtectMemoryRequiresRunningRAM(t *testing.T) {
	m := ramTestVM(t)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	if err := m.ProtectMemory(); err == nil || m.memoryOnly {
		t.Fatal("protected a VM whose RAM is already on disk")
	}
}
