package kubevm

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"kube-vm/control"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
)

// growRunningDisk is replaced in tests, which cannot create KVM guests.
var growRunningDisk = (*vmm.VM).GrowCOWDisk

// ResizeDisk grows one of a VM's writable copy-on-write disks. Running VMs grow
// live and the guest is told to re-read the capacity; stopped VMs have their
// overlay grown so their next start sees the new size. disk is a zero-based
// block index, or -1 to select the VM's only writable CoW disk. The guest
// filesystem must still be grown inside the guest (for example resize2fs).
func (s *vmServer) ResizeDisk(uid string, disk int, size int64) (control.DiskResizeResult, error) {
	if size <= 0 {
		return control.DiskResizeResult{}, errors.New("vm: disk size must be positive")
	}
	s.mu.Lock()
	c := s.vms[uid]
	if c == nil {
		s.mu.Unlock()
		return control.DiskResizeResult{}, fmt.Errorf("vm: unknown uid %q", uid)
	}
	c.mu.Lock()
	var result control.DiskResizeResult
	var err error
	if c.vm != nil {
		s.mu.Unlock()
		result, err = c.resizeRunningDiskLocked(disk, size)
		c.mu.Unlock()
	} else {
		result, err = s.resizeStoppedDiskLocked(c, disk, size)
		c.mu.Unlock()
		s.mu.Unlock()
	}
	return result, errors.Join(err, s.persistController(c))
}

func (c *vmController) resizeRunningDiskLocked(disk int, size int64) (control.DiskResizeResult, error) {
	if c.shuttingDown {
		return control.DiskResizeResult{}, errors.New("vm: instance is stopping")
	}
	index, err := selectResizableDisk(c.block, disk)
	if err != nil {
		return control.DiskResizeResult{}, err
	}
	if index >= len(c.blockDevices) || c.blockDevices[index] == nil {
		return control.DiskResizeResult{}, fmt.Errorf("vm: block %d is not attached to the running VM", index)
	}
	device := c.blockDevices[index]
	previous, err := device.Storage.Size()
	if err != nil {
		return control.DiskResizeResult{}, fmt.Errorf("vm: block %d size: %w", index, err)
	}
	if err := growRunningDisk(c.vm, device, size); err != nil {
		if current, sizeErr := device.Storage.Size(); sizeErr == nil && current == size && current != previous {
			// The overlay grew, so record it even though the guest was not told.
			c.recordDiskSizeLocked(index, size)
			c.logger().Warn("VM disk grew but the guest was not notified", "block", index, "size_bytes", size, "error", err)
			return control.DiskResizeResult{}, fmt.Errorf("vm: block %d grew to %d bytes, but the guest was not notified (it will see the new size after a restart): %w", index, size, err)
		}
		return control.DiskResizeResult{}, fmt.Errorf("vm: resize block %d: %w", index, err)
	}
	c.recordDiskSizeLocked(index, size)
	c.logger().Info("VM disk resized", "block", index, "previous_bytes", previous, "size_bytes", size, "live", true)
	return control.DiskResizeResult{UID: c.uid, Disk: index, Block: c.block[index], PreviousBytes: previous, SizeBytes: size, Live: true}, nil
}

// resizeStoppedDiskLocked runs with the registry lock held, as Delete does, so
// no VM can start and open the overlay while it grows.
func (s *vmServer) resizeStoppedDiskLocked(c *vmController, disk int, size int64) (control.DiskResizeResult, error) {
	if c.shuttingDown || c.closeDisks != nil || s.starting[c.uid] {
		return control.DiskResizeResult{}, errors.New("vm: instance is starting or stopping; retry shortly")
	}
	if c.runDone != nil {
		select {
		case <-c.runDone:
		default:
			return control.DiskResizeResult{}, errors.New("vm: instance is still stopping; retry shortly")
		}
	}
	if len(s.starting) != 0 {
		// In-flight starts may already have opened a shared overlay.
		return control.DiskResizeResult{}, errors.New("vm: another instance is starting; retry when startup completes")
	}
	index, err := selectResizableDisk(c.block, disk)
	if err != nil {
		return control.DiskResizeResult{}, err
	}
	_, overlay, _ := vmconfig.ParseCOWBlockSpec(c.block[index])
	for _, other := range s.vms {
		if other == nil || other == c {
			continue
		}
		other.mu.Lock()
		inUse := other.vm != nil && blocksUseOverlay(other.block, overlay)
		other.mu.Unlock()
		if inUse {
			return control.DiskResizeResult{}, fmt.Errorf("vm: overlay %q is in use by VM %q", overlay, other.uid)
		}
	}
	previous, err := vmconfig.GrowCOWBlockSpec(c.block[index], size)
	if err != nil {
		return control.DiskResizeResult{}, fmt.Errorf("vm: resize block %d: %w", index, err)
	}
	c.recordDiskSizeLocked(index, size)
	c.logger().Info("VM disk resized", "block", index, "previous_bytes", previous, "size_bytes", size, "live", false)
	return control.DiskResizeResult{UID: c.uid, Disk: index, Block: c.block[index], PreviousBytes: previous, SizeBytes: size}, nil
}

func (c *vmController) recordDiskSizeLocked(index int, size int64) {
	if spec, err := vmconfig.SetBlockSpecSize(c.block[index], size); err == nil {
		c.block[index] = spec
	}
}

func blocksUseOverlay(blocks []string, overlay string) bool {
	for _, spec := range blocks {
		if _, other, ok := vmconfig.ParseCOWBlockSpec(spec); ok && filepath.Clean(other) == filepath.Clean(overlay) {
			return true
		}
	}
	return false
}

// selectResizableDisk resolves a zero-based block index, or -1 for the only
// writable copy-on-write block.
func selectResizableDisk(blocks []string, disk int) (int, error) {
	if disk >= 0 {
		if disk >= len(blocks) {
			return 0, fmt.Errorf("vm: block index %d is out of range (VM has %d blocks)", disk, len(blocks))
		}
		if _, _, ok := vmconfig.ParseCOWBlockSpec(blocks[disk]); !ok {
			return 0, fmt.Errorf("vm: block %d is not a writable copy-on-write disk", disk)
		}
		return disk, nil
	}
	if disk != -1 {
		return 0, errors.New("vm: disk index must be nonnegative")
	}
	var candidates []string
	selected := -1
	for i, spec := range blocks {
		if _, _, ok := vmconfig.ParseCOWBlockSpec(spec); ok {
			selected = i
			candidates = append(candidates, strconv.Itoa(i))
		}
	}
	switch len(candidates) {
	case 0:
		return 0, errors.New("vm: VM has no writable copy-on-write disk to resize")
	case 1:
		return selected, nil
	default:
		return 0, fmt.Errorf("vm: multiple copy-on-write disks at block indices %s; select one with disk", strings.Join(candidates, ", "))
	}
}
