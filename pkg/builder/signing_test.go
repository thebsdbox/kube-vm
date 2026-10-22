package builder

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/pkg/imageauth"
)

func TestFinalizeRequiresUnmountAndAcceptsOnlySafeFsckStatus(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("command runner uses sudo for non-root")
	}
	for _, code := range []string{"0", "1", "2", "3", "4", "8"} {
		t.Run(code, func(t *testing.T) {
			dir := t.TempDir()
			private, public, path := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "image")
			if err := imageauth.Keygen(private, public); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(path, []byte("disk"), 0600)
			os.WriteFile(filepath.Join(dir, "e2fsck"), []byte("#!/bin/sh\nexit "+code+"\n"), 0700)
			t.Setenv("PATH", dir)
			if err := finalizeDiskImage(path, func() error { return errors.New("unmount failed") }, private); err == nil {
				t.Fatal("unmount failure ignored")
			}
			if _, err := os.Stat(path + ".sig"); !os.IsNotExist(err) {
				t.Fatal("signed before unmount")
			}
			err := finalizeDiskImage(path, func() error { return nil }, private)
			if code == "0" || code == "1" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(path + ".sig"); err != nil {
					t.Fatal("not signed after successful finalization")
				}
			} else {
				if err == nil {
					t.Fatal("unsafe fsck status accepted")
				}
				if _, err := os.Stat(path + ".sig"); !os.IsNotExist(err) {
					t.Fatal("signed after failed fsck")
				}
			}
		})
	}
}
