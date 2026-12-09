package vmconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
)

const DefaultBaseDiskDir = sharedconfig.DefaultImageDir

const defaultVMDiskDir = "/var/lib/kube-vm/vms"

var configuredStorage struct{ vm, images, snapshots, legacyImages string }

// ConfigureStorage is called once at daemon startup, before any VM operations.
// Empty fields retain the legacy environment and directory behavior.
func ConfigureStorage(vms, images, snapshots string, legacyImages ...string) error {
	legacy := ""
	if len(legacyImages) > 0 {
		legacy = legacyImages[0]
	}
	for _, p := range []string{vms, images, snapshots, legacy} {
		if p != "" && (!filepath.IsAbs(p) || filepath.Clean(p) != p) {
			return fmt.Errorf("storage directories must be clean absolute paths")
		}
	}
	configuredStorage.vm, configuredStorage.images, configuredStorage.snapshots = vms, images, snapshots
	configuredStorage.legacyImages = legacy
	return nil
}

func ResolveSnapshotPath(path string) (string, error) {
	if path == "" || filepath.IsAbs(path) || configuredStorage.snapshots == "" {
		return path, nil
	}
	clean := filepath.Clean(path)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("relative snapshot path escapes configured directory")
	}
	return filepath.Join(configuredStorage.snapshots, clean), nil
}

func effectiveBaseDiskDir() string {
	if configuredStorage.images != "" {
		return configuredStorage.images
	}
	if dir := strings.TrimSpace(os.Getenv("KUBE_VM_BASE_DISK_DIR")); dir != "" {
		return dir
	}
	return DefaultBaseDiskDir
}

func effectiveVMDiskDir() string {
	if configuredStorage.vm != "" {
		return configuredStorage.vm
	}

	if dir := strings.TrimSpace(os.Getenv("KUBE_VM_VM_DIR")); dir != "" {
		return dir
	}
	return defaultVMDiskDir
}

// VMDirectory is the persistent storage root, including legacy environment overrides.
func VMDirectory() string { return effectiveVMDiskDir() }

func ListBaseDisks(dir string) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		var out []string
		for _, directory := range []string{effectiveBaseDiskDir(), configuredStorage.legacyImages} {
			if directory == "" {
				continue
			}
			disks, err := ListBaseDisks(directory)
			if err != nil {
				return nil, err
			}
			out = append(out, disks...)
		}
		sort.Strings(out)
		return out, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read base disk directory %q: %w", dir, err)
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".manifest") || strings.HasSuffix(entry.Name(), ".sig") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("inspect base disk %q: %w", filepath.Join(dir, entry.Name()), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if strings.TrimSpace(path) == "" {
			continue
		}
		out = append(out, filepath.Clean(path))
	}
	sort.Strings(out)
	return out, nil
}

func ResolveBaseDisk(baseDisk string) (string, error) {
	baseDisk = strings.TrimSpace(baseDisk)
	if baseDisk == "" {
		return "", nil
	}
	clean := filepath.Clean(baseDisk)
	baseDir := filepath.Clean(effectiveBaseDiskDir())
	if filepath.IsAbs(clean) {
		for _, dir := range []string{baseDir, configuredStorage.legacyImages} {
			if dir != "" && strings.HasPrefix(clean, dir+string(os.PathSeparator)) {
				return clean, nil
			}
		}
		return "", fmt.Errorf("base disk %q must live under %s", baseDisk, effectiveBaseDiskDir())
	}
	entries, err := ListBaseDisks("")
	if err != nil {
		return "", err
	}
	for _, candidate := range entries {
		if filepath.Base(candidate) == clean || filepath.Clean(candidate) == filepath.Clean(baseDir+string(os.PathSeparator)+clean) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("base disk %q was not found in %s", baseDisk, effectiveBaseDiskDir())
}

func PrepareVMOverlayForBaseDisk(uid, baseDisk string) (string, error) {
	if err := ValidateStorageUID(uid); err != nil {
		return "", err
	}
	basePath, err := ResolveBaseDisk(baseDisk)
	if err != nil {
		return "", err
	}
	vmDir := filepath.Join(effectiveVMDiskDir(), uid)
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return "", fmt.Errorf("create VM storage dir %q: %w", vmDir, err)
	}
	overlayPath := filepath.Join(vmDir, filepath.Base(basePath))
	f, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return "", fmt.Errorf("create CoW overlay %q: %w", overlayPath, err)
	}
	_ = f.Close()
	return overlayPath, nil
}

func EncodeBaseDiskCOWSpec(baseDisk, uid string) (string, error) {
	basePath, err := ResolveBaseDisk(baseDisk)
	if err != nil {
		return "", err
	}
	overlayPath, err := PrepareVMOverlayForBaseDisk(uid, basePath)
	if err != nil {
		return "", err
	}
	return EncodeCOWBlockSpec(basePath, overlayPath)
}

// ValidateStorageUID prevents VM identifiers from escaping the storage directory.
func ValidateStorageUID(uid string) error {
	if uid == "" || uid == "." || uid == ".." || len(uid) > 255 {
		return fmt.Errorf("VM uid must be a single safe filename component")
	}
	for _, r := range uid {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return fmt.Errorf("VM uid must be a single safe filename component")
		}
	}
	return nil
}

// NewProvisioningOverlay reserves a VM storage directory (private when newly
// created), but deliberately leaves the overlay absent for diskimage.Provision's
// exclusive creation. Relaunching a UID reuses its directory and selects a new
// overlay name; overlays from earlier launches are never replaced. Cleanup
// removes only a directory created by this call.
func NewProvisioningOverlay(uid, baseDisk string) (basePath, overlayPath string, cleanup func(), err error) {
	if err = ValidateStorageUID(uid); err != nil {
		return
	}
	basePath, err = ResolveBaseDisk(baseDisk)
	if err != nil {
		return
	}
	root := effectiveVMDiskDir()
	if err = os.MkdirAll(root, 0o755); err != nil {
		return
	}
	vmDir := filepath.Join(root, uid)
	createdDir := false
	if err = os.Mkdir(vmDir, 0o700); err == nil {
		createdDir = true
	} else if !errors.Is(err, os.ErrExist) {
		return
	}
	removeDir := func() {
		if createdDir {
			_ = os.Remove(vmDir)
		}
	}
	info, err := os.Lstat(vmDir)
	if err != nil || !info.IsDir() {
		removeDir()
		return "", "", nil, storageDirError("VM storage", vmDir, err)
	}
	overlayPath, err = freshProvisioningPath(vmDir, filepath.Base(basePath))
	if err != nil {
		removeDir()
		return "", "", nil, err
	}
	return basePath, overlayPath, removeDir, nil
}

// storageDirError explains why an existing per-VM storage path is unusable.
func storageDirError(kind, dir string, statErr error) error {
	if statErr != nil {
		return fmt.Errorf("%s directory %q cannot be used: %w", kind, dir, statErr)
	}
	return fmt.Errorf("%s path %q already exists but is not a real directory; remove it or choose another VM uid", kind, dir)
}

const maxProvisioningOverlays = 1024

// freshProvisioningPath returns name in dir when absent, otherwise the first
// absent "name.provision-N". Existing files and symlinks are never reused.
func freshProvisioningPath(dir, name string) (string, error) {
	for i := 0; i < maxProvisioningOverlays; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s.provision-%d", name, i)
		}
		path := filepath.Join(dir, candidate)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("too many provisioning overlays in %q; delete the VM or remove old overlays", dir)
}
