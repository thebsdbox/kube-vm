//go:build linux

package vmm

import (
	"errors"

	"kube-vm/virtio"
)

// GrowCOWDisk grows one of this VM's writable copy-on-write disks and raises a
// virtio configuration change so the guest driver re-reads its capacity. The
// guest filesystem must still be grown inside the guest (for example with
// resize2fs). Paused VMs are rejected, like balloon target changes.
func (m *VM) GrowCOWDisk(device *virtio.BlockDevice, size int64) error {
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if m.IsPaused() {
		return errors.New("cannot resize a disk while the VM is paused; resume it first")
	}
	if device == nil || device.ReadOnly || device.ConfigChange == nil {
		return errors.New("only writable copy-on-write disks can be resized")
	}
	cow, ok := device.Storage.(*virtio.COWStorage)
	if !ok {
		return errors.New("only writable copy-on-write disks can be resized")
	}
	if !device.ConfigChange.Attached() {
		return errors.New("disk is not attached to a virtio transport")
	}
	if err := cow.Grow(size); err != nil {
		return err
	}
	device.Metrics.SetCapacity(uint64(size))
	return device.ConfigChange.Notify()
}
