package vmconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

type BootArtifacts struct {
	Kernels        []string `json:"kernels"`
	Ramdisks       []string `json:"ramdisks"`
	UnifiedKernels []string `json:"unified_kernels"`
}

type BootCatalog struct {
	kernels, ramdisks, unified string
}

func OpenBootCatalog(dataDir string) (BootCatalog, error) {
	if dataDir == "" {
		dataDir = "/var/lib/kube-vm"
	}
	if !filepath.IsAbs(dataDir) || filepath.Clean(dataDir) != dataDir || dataDir == "/" {
		return BootCatalog{}, fmt.Errorf("invalid boot artifact data directory %q: expected a clean absolute directory", dataDir)
	}
	c := BootCatalog{
		kernels:  filepath.Join(dataDir, "kernels"),
		ramdisks: filepath.Join(dataDir, "ramdisks"),
		unified:  filepath.Join(dataDir, "unified-kernels"),
	}
	for _, path := range []string{c.kernels, c.ramdisks, c.unified} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return BootCatalog{}, err
		}
		if info, err := os.Lstat(path); err != nil {
			return BootCatalog{}, err
		} else if !info.IsDir() {
			return BootCatalog{}, fmt.Errorf("boot artifact path %q is not a directory", path)
		}
	}
	return c, nil
}

func (c BootCatalog) List() (BootArtifacts, error) {
	var artifacts BootArtifacts
	for _, group := range []struct {
		path string
		list *[]string
	}{{c.kernels, &artifacts.Kernels}, {c.ramdisks, &artifacts.Ramdisks}, {c.unified, &artifacts.UnifiedKernels}} {
		files, err := listBootFiles(group.path)
		if err != nil {
			return BootArtifacts{}, err
		}
		*group.list = files
	}
	return artifacts, nil
}

func listBootFiles(path string) ([]string, error) {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && !strings.HasSuffix(name, ".sig") && !strings.HasSuffix(name, ".manifest") {
			files = append(files, filepath.Join(path, name))
		}
	}
	sort.Strings(files)
	return files, nil
}
