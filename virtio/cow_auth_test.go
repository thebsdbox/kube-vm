package virtio

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestCOWDigestRejectsSameSizeSubstitution(t *testing.T) {
	overlay, err := os.Create(filepath.Join(t.TempDir(), "overlay"))
	if err != nil {
		t.Fatal(err)
	}
	defer overlay.Close()
	base := &MemStorage{Bytes: bytes.Repeat([]byte("a"), 8192)}
	cs, err := OpenCOWStorage(base, overlay)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.WriteAt([]byte("overlay"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCOWStorage(&MemStorage{Bytes: bytes.Repeat([]byte("b"), 8192)}, overlay); err == nil {
		t.Fatal("same-size substitute accepted")
	}
	if _, err := OpenCOWStorage(base, overlay); err != nil {
		t.Fatal(err)
	}
}

func TestCOWLegacyOnlyWhenNotAuthenticated(t *testing.T) {
	overlay, err := os.Create(filepath.Join(t.TempDir(), "overlay"))
	if err != nil {
		t.Fatal(err)
	}
	defer overlay.Close()
	h := cowStorageHeader{Magic: cowStorageMagic, Version: 1, ClusterSize: 4096, Size: 8192}
	if err := binary.Write(overlay, binary.LittleEndian, h); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCOWStorage(&MemStorage{Bytes: make([]byte, 8192)}, overlay); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(t.TempDir(), "base"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	file.Truncate(8192)
	digest := [32]byte{}
	if _, err := OpenCOWStorage(&FileStorage{File: file, AuthenticatedDigest: &digest}, overlay); err == nil {
		t.Fatal("unbound legacy overlay accepted for verified base")
	}
	if _, err := OpenCOWStorage(&FileStorage{File: file, AuthenticatedDigest: &digest, LegacyOverlayAllowed: true}, overlay); err != nil {
		t.Fatal("optional legacy compatibility rejected:", err)
	}
}
