package virtio

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCOWStoragePreservesBaseAndPersistsOverlay(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.img")
	overlayPath := filepath.Join(dir, "base.overlay")

	baseData := bytes.Repeat([]byte("0123456789abcdef"), 512)
	if err := os.WriteFile(basePath, baseData, 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}

	baseFile, err := os.Open(basePath)
	if err != nil {
		t.Fatalf("open base: %v", err)
	}
	defer baseFile.Close()

	overlayFile, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open overlay: %v", err)
	}
	defer overlayFile.Close()

	storage, err := openCOWStorage(&FileStorage{File: baseFile}, overlayFile, 4096)
	if err != nil {
		t.Fatalf("open cow storage: %v", err)
	}

	patch := []byte("PATCHED")
	if n, err := storage.WriteAt(patch, 100); err != nil || n != len(patch) {
		t.Fatalf("WriteAt = (%d, %v), want (%d, nil)", n, err, len(patch))
	}
	if err := storage.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	got := make([]byte, 160)
	if _, err := storage.ReadAt(got, 64); err != nil {
		t.Fatalf("ReadAt after write: %v", err)
	}
	if !bytes.Equal(got[36:36+len(patch)], patch) {
		t.Fatalf("patched bytes = %q, want %q", got[36:36+len(patch)], patch)
	}

	baseCheck := make([]byte, len(patch))
	if _, err := (&FileStorage{File: baseFile}).ReadAt(baseCheck, 100); err != nil {
		t.Fatalf("read base: %v", err)
	}
	if bytes.Equal(baseCheck, patch) {
		t.Fatalf("base image mutated: got %q", baseCheck)
	}

	reopenedOverlay, err := os.OpenFile(overlayPath, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("reopen overlay: %v", err)
	}
	defer reopenedOverlay.Close()

	reopened, err := openCOWStorage(&FileStorage{File: baseFile}, reopenedOverlay, 4096)
	if err != nil {
		t.Fatalf("reopen cow storage: %v", err)
	}

	reopenedBuf := make([]byte, len(patch))
	if _, err := reopened.ReadAt(reopenedBuf, 100); err != nil {
		t.Fatalf("reopened ReadAt: %v", err)
	}
	if !bytes.Equal(reopenedBuf, patch) {
		t.Fatalf("reopened bytes = %q, want %q", reopenedBuf, patch)
	}
}

func openTestCOW(t *testing.T, basePath, overlayPath string) *COWStorage {
	t.Helper()
	baseFile, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { baseFile.Close() })
	overlayFile, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { overlayFile.Close() })
	storage, err := OpenCOWStorage(&FileStorage{File: baseFile}, overlayFile)
	if err != nil {
		t.Fatalf("open cow storage: %v", err)
	}
	return storage
}

func overlayVersion(t *testing.T, path string) uint32 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(data[16]) | uint32(data[17])<<8 | uint32(data[18])<<16 | uint32(data[19])<<24
}

func TestCOWStorageGrowZeroFillsAndPersists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	basePath, overlayPath := filepath.Join(dir, "base.img"), filepath.Join(dir, "vm.overlay")
	// A partial final base cluster exercises clamping base reads after growth.
	baseData := bytes.Repeat([]byte{0xAB}, 4096+512)
	if err := os.WriteFile(basePath, baseData, 0o644); err != nil {
		t.Fatal(err)
	}
	storage := openTestCOW(t, basePath, overlayPath)
	if _, err := storage.WriteAt([]byte("early"), 4096); err != nil {
		t.Fatal(err)
	}
	if v := overlayVersion(t, overlayPath); v != 1 {
		t.Fatalf("ungrown overlay version = %d, want 1", v)
	}
	if err := storage.Grow(int64(len(baseData)) - 512); err == nil {
		t.Fatal("shrink succeeded")
	}
	if err := storage.Grow(20000); err == nil {
		t.Fatal("unaligned size succeeded")
	}
	const grown = 4 * 4096
	if err := storage.Grow(grown); err != nil {
		t.Fatalf("Grow: %v", err)
	}
	if err := storage.Grow(grown); err != nil {
		t.Fatalf("same-size Grow: %v", err)
	}
	if v := overlayVersion(t, overlayPath); v != 2 {
		t.Fatalf("grown overlay version = %d, want 2", v)
	}
	if size, _ := storage.Size(); size != grown {
		t.Fatalf("Size = %d, want %d", size, grown)
	}
	got := make([]byte, grown)
	if _, err := storage.ReadAt(got, 0); err != nil {
		t.Fatalf("ReadAt grown disk: %v", err)
	}
	want := make([]byte, grown)
	copy(want, baseData)
	copy(want[4096:], "early")
	if !bytes.Equal(got, want) {
		t.Fatal("grown disk does not preserve base data and zero-fill new space")
	}
	// Writing the partial base cluster must keep zeros beyond the base.
	if _, err := storage.WriteAt([]byte("tail"), 4096+256); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.WriteAt([]byte("new"), grown-3); err != nil {
		t.Fatalf("write past base: %v", err)
	}
	copy(want[4096+256:], "tail")
	copy(want[grown-3:], "new")

	reopened := openTestCOW(t, basePath, overlayPath)
	if size, _ := reopened.Size(); size != grown {
		t.Fatalf("reopened Size = %d, want %d", size, grown)
	}
	if _, err := reopened.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("reopened grown disk differs")
	}
	if _, err := reopened.ReadAt(make([]byte, 1), grown); err == nil {
		t.Fatal("read beyond grown size succeeded")
	}
}

func TestCOWStorageRejectsMetadataInVersionOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	basePath, overlayPath := filepath.Join(dir, "base.img"), filepath.Join(dir, "vm.overlay")
	if err := os.WriteFile(basePath, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	storage := openTestCOW(t, basePath, overlayPath)
	if err := storage.Grow(8192); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(overlayPath)
	if err != nil {
		t.Fatal(err)
	}
	data[16] = 1
	if err := os.WriteFile(overlayPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	baseFile, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer baseFile.Close()
	overlayFile, err := os.OpenFile(overlayPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer overlayFile.Close()
	if _, err := OpenCOWStorage(&FileStorage{File: baseFile}, overlayFile); err == nil {
		t.Fatal("version 1 overlay with a resize record was accepted")
	}
}
