//go:build linux && amd64

package vmm_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/pkg/memorycrypt"
	"kube-vm/vmm"
)

func TestEncryptedCheckpointSaveAndFreshRestore(t *testing.T) {
	if isGuest {
		t.Skip("host-only KVM encryption test")
	}
	requireKVM(t)
	previous := memorycrypt.Default
	manager := &memorycrypt.Manager{}
	memorycrypt.Default = manager
	t.Cleanup(func() {
		memorycrypt.Default = previous
		_ = manager.Close()
	})
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := manager.Configure(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Manage("generate", nil); err != nil {
		t.Fatal(err)
	}
	source, err := vmm.New(vmm.Config{MemSize: vmm.MemSizeMin, NumCPU: 1, Loader: checkpointLoopLoader{}})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	path := filepath.Join(t.TempDir(), "encrypted.snap")
	if err := source.SaveState(path); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(ciphertext, []byte("KVMENC01")) {
		t.Fatal("SaveState published an unencrypted checkpoint")
	}
	saved, err := vmm.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := saved.ValidateRestore(); err != nil {
		t.Fatal(err)
	}
	restored, err := vmm.New(vmm.Config{
		MemSize: saved.Config.MemSize, NumCPU: saved.Config.NumCPU,
		Snapshot: saved, SnapshotConfig: saved.Config,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err := restored.Pause(vmm.PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "restored.snap")
	if err := restored.SaveState(copyPath); err != nil {
		t.Fatal(err)
	}
	copyState, err := vmm.ReadSnapshot(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved.Mem, copyState.Mem) || saved.CPU[0].Hardware.Regs != copyState.CPU[0].Hardware.Regs {
		t.Fatal("encrypted checkpoint restore or saving spilled encrypted RAM changed guest state")
	}
	if err := restored.Resume(); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(t.TempDir(), "explicit-plaintext.snap")
	if err := restored.SaveState(plainPath, vmm.SnapshotOptions{NoEncryption: true}); err != nil {
		t.Fatal(err)
	}
	plainFile, err := os.ReadFile(plainPath)
	if err != nil || bytes.HasPrefix(plainFile, []byte("KVMENC01")) {
		t.Fatalf("explicit plaintext save still encrypted: %v", err)
	}
	if _, err := vmm.ReadSnapshotWithOptions(plainPath, vmm.SnapshotOptions{}); err == nil {
		t.Fatal("default restore accepted plaintext without the opt-out")
	}
	plainState, err := vmm.ReadSnapshotWithOptions(plainPath, vmm.SnapshotOptions{NoEncryption: true})
	if err != nil || !bytes.Equal(saved.Mem, plainState.Mem) {
		t.Fatalf("plaintext checkpoint lost RAM: %v", err)
	}
	if err := restored.RestoreState(plainPath, vmm.SnapshotOptions{NoEncryption: true}); err != nil {
		t.Fatal(err)
	}
	nextPath := filepath.Join(t.TempDir(), "encrypted-again.snap")
	if err := restored.SaveState(nextPath); err != nil {
		t.Fatal(err)
	}
	nextFile, err := os.ReadFile(nextPath)
	if err != nil || !bytes.HasPrefix(nextFile, []byte("KVMENC01")) {
		t.Fatalf("plaintext restore changed future default saves: %v", err)
	}
}
