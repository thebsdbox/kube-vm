package kubevm

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"

	"kube-vm/pkg/diskimage"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
	"kube-vm/vmnet"
)

type provisionFunc func(string, string, []diskimage.Entry) error
type provisionSSHFunc func(string, string, []diskimage.Entry, diskimage.SSHAccess, string) (string, error)

func buildStartConfig(opts vmconfig.Options, provisioned bool, build func(vmconfig.Options) (vmm.Config, vmnet.Config, error)) (vmm.Config, vmnet.Config, func(), error) {
	var disks []virtio.BlockStorage
	if observe := opts.OnBlockDevice; provisioned || observe != nil {
		opts.OnBlockDevice = func(device *virtio.BlockDevice) {
			if provisioned {
				disks = append(disks, device.Storage)
			}
			if observe != nil {
				observe(device)
			}
		}
	}
	var once sync.Once
	closeDisks := func() {
		once.Do(func() {
			for _, storage := range disks {
				closeStartupStorage(storage)
			}
		})
	}
	cfg, netCfg, err := build(opts)
	if err != nil {
		closeDisks()
	}
	return cfg, netCfg, closeDisks, err
}

func closeStartupStorage(storage virtio.BlockStorage) {
	switch storage := storage.(type) {
	case *virtio.COWStorage:
		_ = storage.Overlay.Close()
		closeStartupStorage(storage.Base)
	case *virtio.FileStorage:
		_ = storage.File.Close()
	}
}

// prepareProvisioning never precreates the overlay: Provision owns its exclusive
// creation and removes it on failure. A successful result transfers cleanup to Start.
func prepareProvisioning(uid string, payload map[string]any, entries []diskimage.Entry, provision provisionFunc) (func(), error) {
	return prepareProvisioningStorage(uid, payload, entries, provision, len(entries) != 0)
}

func prepareProvisioningStorage(uid string, payload map[string]any, entries []diskimage.Entry, provision provisionFunc, requested bool) (func(), error) {
	if !requested {
		return func() {}, nil
	}
	if asString(payload, "snapshot", "") != "" {
		return nil, errors.New("vm: provisioning is not supported with snapshots")
	}
	blocks := append([]string(nil), asStringSlice(payload, "block")...)
	var base, overlay string
	cleanupDir := func() {}
	if baseDisk := strings.TrimSpace(asString(payload, "base_disk", "")); baseDisk != "" {
		var err error
		base, overlay, cleanupDir, err = vmconfig.NewProvisioningOverlay(uid, baseDisk)
		if err != nil {
			return nil, fmt.Errorf("vm: cannot prepare private provisioning storage: %w", err)
		}
		spec, err := vmconfig.EncodeCOWBlockSpec(base, overlay)
		if err != nil {
			cleanupDir()
			return nil, errors.New("vm: cannot prepare provisioning block")
		}
		blocks = append(blocks, spec)
	} else {
		count := 0
		for _, block := range blocks {
			spec, ro := strings.CutSuffix(strings.TrimSpace(block), ":ro")
			u, err := url.Parse(spec)
			if err != nil || ro || u.Host != "" || u.User != nil ||
				(u.Scheme != "cow" && u.Scheme != "file" && u.Scheme != "") {
				continue
			}
			path := u.Path
			if path == "" {
				path = u.Opaque
			}
			if path == "" || u.Query().Get("overlay") == "" {
				continue
			}
			count++
			base, overlay = path, u.Query().Get("overlay")
		}
		if count != 1 {
			return nil, errors.New("vm: provisioning requires base_disk or exactly one writable local COW block")
		}
	}
	// Reject existing files and symlinks before invoking the provisioner. Its
	// O_EXCL creation also protects against another request racing this check.
	if _, err := os.Lstat(overlay); !errors.Is(err, os.ErrNotExist) {
		cleanupDir()
		return nil, errors.New("vm: provisioning requires a fresh absent overlay")
	}
	if err := provision(base, overlay, entries); err != nil {
		cleanupDir()
		return nil, errors.New("vm: disk provisioning failed")
	}
	payload["block"] = blocks
	delete(payload, "base_disk")
	return func() {
		_ = os.Remove(overlay)
		cleanupDir()
	}, nil
}

func withoutProvision(payload map[string]any) map[string]any {
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		if key != "provision" && key != "ssh_access" {
			out[key] = value
		}
	}
	return out
}

func (s *vmServer) reserveStart(uid string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, errors.New("vm: server is shutting down")
	}
	if s.starting[uid] {
		return nil, fmt.Errorf("vm: uid already exists: VM %q is already starting", uid)
	}
	if vm, exists := s.vms[uid]; exists {
		if vm == nil || !vm.fullyStopped() {
			state := "registered"
			if vm != nil {
				state = vm.Status()
			}
			return nil, fmt.Errorf("vm: uid already exists: VM %q is %s; stop it or choose another uid", uid, state)
		}
		if vm.runDone != nil {
			select {
			case <-vm.runDone:
			default:
				return nil, fmt.Errorf("vm: previous instance of %q is still stopping; retry shortly", uid)
			}
		}
	}
	if s.starting == nil {
		s.starting = make(map[string]bool)
	}
	s.starting[uid] = true
	s.starts.Add(1)
	return func() {
		s.mu.Lock()
		delete(s.starting, uid)
		s.mu.Unlock()
		s.starts.Done()
	}, nil
}

// removeStaleVSockSocket deletes a VM's vsock socket left behind by a daemon
// that exited without stopping the VM. The daemon owns the sockets beside its
// control socket (which control.Serve also replaces), and reserveStart rules
// out a live VM with this uid, so an existing socket is stale.
func removeStaleVSockSocket(log *slog.Logger, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vm: vsock socket %q: %w", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("vm: vsock socket path %q already exists and is not a socket; remove it or choose another uid", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("vm: remove stale vsock socket %q: %w", path, err)
	}
	log.Info("Removed stale vsock socket from an earlier run", "path", path)
	return nil
}
