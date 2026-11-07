//go:build linux

package vmm

import (
	"errors"
	"fmt"

	"kube-vm/virtio"

	"golang.org/x/sys/unix"
)

func (m *VM) MemoryBalloon() virtio.BalloonStatus {
	if m == nil || m.balloon == nil {
		return virtio.BalloonStatus{}
	}
	return m.balloon.Status()
}

func (m *VM) SetMemoryTarget(target uint64) error {
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if m.balloon == nil {
		return errors.New("memory balancing is disabled")
	}
	if m.IsPaused() {
		return errors.New("cannot change balloon target while VM is paused")
	}
	return m.balloon.SetTarget(target)
}

func (m *VM) discardBalloonPages(addr uint64, size int) error {
	if addr%virtio.BalloonPageSize != 0 || size <= 0 || size%virtio.BalloonPageSize != 0 {
		return errors.New("balloon discard must cover aligned whole pages")
	}
	pages, err := m.memoryAt(addr, size)
	if err != nil {
		return err
	}
	if err := unix.Madvise(pages, unix.MADV_DONTNEED); err != nil {
		return fmt.Errorf("release balloon RAM: %w", err)
	}
	return nil
}
