package kubevm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/vmconfig"
)

func TestListBaseDisksReturnsFilesAndErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBE_VM_BASE_DISK_DIR", dir)
	if err := vmconfig.ConfigureStorage("", "", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vmconfig.ConfigureStorage("", "", "") })
	want := []string{filepath.Join(dir, "a.img"), filepath.Join(dir, "b.img")}
	for _, path := range want {
		if err := os.WriteFile(path, []byte("base"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	server := &vmServer{}
	if disks, err := server.listBaseDisks(); err != nil || !reflect.DeepEqual(disks, want) {
		t.Fatalf("base disk discovery = %v, %v; want %v", disks, err, want)
	}
	invalidDir := filepath.Join(dir, "a.img")
	if err := vmconfig.ConfigureStorage("", dir, "", invalidDir); err != nil {
		t.Fatal(err)
	}
	if disks, err := server.listBaseDisks(); err == nil || !strings.Contains(err.Error(), invalidDir) || disks != nil {
		t.Fatalf("discovery failure hidden: %v, %v", disks, err)
	}
}
