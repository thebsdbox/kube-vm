//go:build linux

package vmm

import (
	"strings"
	"testing"
)

func TestNestedVirtualizationRejectsCheckpointOperations(t *testing.T) {
	m := &VM{nestedVirtualization: true}
	if _, err := m.captureSnapshot(t.TempDir()); err == nil || !strings.Contains(err.Error(), "nested virtualization") {
		t.Fatalf("captureSnapshot() error = %v, want nested virtualization rejection", err)
	}
	if err := m.restoreSnapshot(&VMSnapshot{}); err == nil || !strings.Contains(err.Error(), "nested virtualization") {
		t.Fatalf("restoreSnapshot() error = %v, want nested virtualization rejection", err)
	}

	cfg := Config{
		MemSize:              MemSizeMin,
		NumCPU:               1,
		NestedVirtualization: true,
		Snapshot:             &VMSnapshot{},
	}
	if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "nested virtualization") {
		t.Fatalf("validate() error = %v, want nested snapshot restore rejection", err)
	}
}
