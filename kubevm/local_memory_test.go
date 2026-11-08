package kubevm

import (
	"context"
	"testing"

	"kube-vm/vmm"
)

func TestLocalMemoryBalancerUsesEffectiveConfiguration(t *testing.T) {
	vm := &vmm.VM{}
	if localMemoryBalancer(vm, vmm.Config{MemSize: 512 << 20}) != nil {
		t.Fatal("disabled local launch started balancing")
	}
	cfg := vmm.Config{
		MemSize: 512 << 20, MemoryBalancing: true, MemoryMin: 128 << 20,
		SnapshotConfig: vmm.SnapshotConfig{MemSize: 512 << 20, MemoryBalancing: true, MemoryMin: 128 << 20},
	}
	server := localMemoryBalancer(vm, cfg)
	if server == nil || server.vms["local"].vm != vm || server.vms["local"].memMiB != 512 {
		t.Fatal("local or restored enabled configuration did not register the automatic policy")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	server.balanceMemory(ctx)
}
