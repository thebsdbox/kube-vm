package kubevm

import (
	"errors"
	"fmt"

	"kube-vm/vmconfig"
)

// Delete forgets a stopped VM and removes its managed CoW overlays. Holding the
// registry lock excludes starts/replacements throughout storage cleanup.
func (s *vmServer) Delete(uid string) error {
	if err := vmconfig.ValidateStorageUID(uid); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starting[uid] {
		return errors.New("vm: instance is starting; cannot delete")
	}
	if len(s.starting) != 0 {
		// In-flight starts may already have opened a shared disk but have not
		// yet published their controller and storage references.
		return errors.New("vm: another instance is starting; retry deletion when startup completes")
	}
	c := s.vms[uid]
	if c == nil {
		return fmt.Errorf("vm: unknown uid %q", uid)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vm != nil || c.shuttingDown || c.closeDisks != nil {
		return errors.New("vm: only fully stopped VMs can be deleted; stop the VM first")
	}
	if c.runDone != nil {
		select {
		case <-c.runDone:
		default:
			return errors.New("vm: instance is still stopping; retry deletion after cleanup completes")
		}
	}
	// Protect this VM's bases and boot files, plus every disk/boot file still
	// referenced by another registered VM (even one which is stopped).
	protected := []string{c.kernel, c.initrd, c.iso, c.firmware}
	for _, block := range c.block {
		paths := vmconfig.BlockStoragePaths([]string{block})
		if len(paths) > 0 {
			protected = append(protected, paths[0])
		}
	}
	for _, other := range s.vms {
		if other == nil || other == c {
			continue
		}
		other.mu.Lock()
		protected = append(protected, vmconfig.BlockStoragePaths(other.block)...)
		protected = append(protected, other.kernel, other.initrd, other.iso, other.firmware)
		other.mu.Unlock()
	}
	if err := vmconfig.RemoveVMOverlays(uid, c.block, protected); err != nil {
		return fmt.Errorf("vm: delete %q storage: %w", uid, err)
	}
	if err := s.removeInstance(uid); err != nil {
		return fmt.Errorf("vm: delete %q inventory: %w", uid, err)
	}
	delete(s.vms, uid)
	vmLogger(uid).Info("VM deleted")
	return nil
}
