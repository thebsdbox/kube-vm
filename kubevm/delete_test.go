package kubevm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/vmconfig"
	"kube-vm/vmm"
)

func TestDeleteStoppedVMAndStorage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(root, "vms"))
	base := filepath.Join(root, "base.raw")
	if err := os.WriteFile(base, []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, _, err := vmconfig.PrepareAutoCOW("guest", []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	c := &vmController{uid: "guest", block: blocks, runDone: done}
	s := &vmServer{vms: map[string]*vmController{"guest": c}}
	if err := s.Delete("guest"); err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 0 || len(s.vmStats()) != 0 {
		t.Fatal("deleted VM still visible")
	}
	if _, err := s.Examine("guest"); err == nil {
		t.Fatal("deleted VM still examinable")
	}
	if _, err := os.Stat(filepath.Join(root, "vms", "guest")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed storage remains: %v", err)
	}
	if data, err := os.ReadFile(base); err != nil || string(data) != "base" {
		t.Fatalf("base modified: %q, %v", data, err)
	}
	release, err := s.reserveStart("guest")
	if err != nil {
		t.Fatalf("UID cannot be reused: %v", err)
	}
	release()
	if err := s.Delete("guest"); err == nil {
		t.Fatal("unknown VM accepted")
	}
}

func TestDeleteRejectsLiveAndIncompleteVMs(t *testing.T) {
	for _, mode := range []string{"running", "paused", "stopping", "run cleanup", "open disks", "starting", "other starting", "unknown", "unsafe uid"} {
		t.Run(mode, func(t *testing.T) {
			c := &vmController{uid: "guest"}
			s := &vmServer{vms: map[string]*vmController{"guest": c}, starting: map[string]bool{}}
			uid := "guest"
			switch mode {
			case "running", "paused":
				c.vm = &vmm.VM{}
				if mode == "paused" {
					if err := c.vm.Pause(); err != nil {
						t.Fatal(err)
					}
				}
			case "stopping":
				c.shuttingDown = true
			case "run cleanup":
				c.runDone = make(chan struct{})
			case "open disks":
				c.closeDisks = func() {}
			case "starting":
				s.starting[uid] = true
			case "other starting":
				s.starting["other"] = true
			case "unknown":
				uid = "unknown"
			case "unsafe uid":
				uid = "../guest"
			}
			if err := s.Delete(uid); err == nil {
				t.Fatal("unsafe deletion accepted")
			}
			if s.vms["guest"] != c {
				t.Fatal("rejected deletion removed registry entry")
			}
		})
	}
}

func TestDeleteSharedOverlayKeepsRegistryAndFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(root, "vms"))
	base := filepath.Join(root, "base.raw")
	if err := os.WriteFile(base, []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, _, err := vmconfig.PrepareAutoCOW("guest", []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	c := &vmController{uid: "guest", block: blocks}
	s := &vmServer{vms: map[string]*vmController{
		"guest": c, "other": {uid: "other", block: blocks},
	}}
	if err := s.Delete("guest"); err == nil || !strings.Contains(err.Error(), "referenced") {
		t.Fatalf("shared disk deletion: %v", err)
	}
	if s.vms["guest"] != c {
		t.Fatal("failed deletion lost registry entry")
	}
	for _, path := range vmconfig.BlockStoragePaths(blocks) {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("shared storage removed: %v", err)
		}
	}
	delete(s.vms, "other")
	if err := s.Delete("guest"); err != nil {
		t.Fatalf("retry after removing shared reference: %v", err)
	}
}
