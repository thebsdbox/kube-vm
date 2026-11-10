package vmconfig

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// BlockStoragePaths returns local base and overlay paths, never remote URLs.
// Both are protected when another VM still references a disk.
func BlockStoragePaths(blocks []string) []string {
	var paths []string
	for _, spec := range blocks {
		spec, _ = strings.CutSuffix(strings.TrimSpace(spec), ":ro")
		u, err := url.Parse(spec)
		if err != nil || u.Host != "" || u.User != nil {
			continue
		}
		switch u.Scheme {
		case "", "file", "cow":
		default:
			continue
		}
		base := u.Path
		if base == "" {
			base = u.Opaque
		}
		if base != "" {
			paths = append(paths, base)
		}
		if overlay := u.Query().Get("overlay"); overlay != "" {
			paths = append(paths, overlay)
		}
	}
	return paths
}

// RemoveVMOverlays removes only referenced overlays directly inside the VM's
// managed directory. Unknown files, external overlays and protected images are
// never recursively removed. The caller must prevent concurrent VM starts.
func RemoveVMOverlays(uid string, blocks, protected []string) error {
	if err := ValidateStorageUID(uid); err != nil {
		return err
	}
	rootPath, err := filepath.Abs(effectiveVMDiskDir())
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(uid)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("VM storage %q is not a real directory", uid)
	}
	dir, err := root.OpenRoot(uid)
	if err != nil {
		return err
	}
	defer dir.Close()
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return fmt.Errorf("VM storage changed during deletion")
	}
	vmDir := filepath.Join(rootPath, uid)
	var names []string
	seen := make(map[string]bool)
	for _, spec := range blocks {
		spec, _ = strings.CutSuffix(strings.TrimSpace(spec), ":ro")
		u, err := url.Parse(spec)
		if err != nil || (u.Scheme != "cow" && u.Scheme != "file" && u.Scheme != "") || u.Host != "" || u.User != nil {
			continue
		}
		overlay := u.Query().Get("overlay")
		if overlay == "" {
			continue
		}
		path, err := filepath.Abs(overlay)
		if err != nil {
			return err
		}
		if filepath.Dir(path) != vmDir || seen[path] {
			continue
		}
		seen[path] = true
		name := filepath.Base(path)
		file, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !file.Mode().IsRegular() {
			return fmt.Errorf("refusing to delete non-regular overlay %q", path)
		}
		for _, keep := range protected {
			if keep == "" {
				continue
			}
			absolute, err := filepath.Abs(keep)
			if err != nil {
				return err
			}
			other, statErr := os.Stat(absolute)
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return statErr
			}
			if absolute == path || (other != nil && os.SameFile(file, other)) {
				return fmt.Errorf("overlay %q is still referenced as an image or by another VM", path)
			}
		}
		names = append(names, name)
	}
	// Validate all candidates before deleting any file. Removal failures leave
	// the controller registered so the operation can be retried.
	for _, name := range names {
		if err := dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := root.Remove(uid); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	return nil
}
