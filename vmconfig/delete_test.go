package vmconfig

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveVMOverlaysPreservesUnownedStorage(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	blocks, _, err := PrepareAutoCOW("guest", []string{base, base}, false)
	if err != nil {
		t.Fatal(err)
	}
	manual := filepath.Join(t.TempDir(), "manual.overlay")
	unknown := filepath.Join(root, "guest", "keep.snapshot")
	for _, path := range []string{manual, unknown} {
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spec, _ := EncodeCOWBlockSpec(base, manual)
	blocks = append(blocks, spec, base+":ro")
	if err := RemoveVMOverlays("guest", blocks, []string{base}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{base, manual, unknown} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("protected file %s removed: %v", path, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "guest"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep.snapshot" {
		t.Fatalf("managed overlays not removed: %v, %v", entries, err)
	}
	if err := RemoveVMOverlays("guest", blocks, []string{base}); err != nil {
		t.Fatalf("retry should tolerate missing overlays: %v", err)
	}
}

func TestRemoveVMOverlaysRemovesEmptyDirectory(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	blocks, _, err := PrepareAutoCOW("guest", []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveVMOverlays("guest", blocks, []string{base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "guest")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VM directory not removed: %v", err)
	}
	if err := RemoveVMOverlays("guest", blocks, nil); err != nil {
		t.Fatalf("missing directory should be harmless: %v", err)
	}
}

func TestRemoveVMOverlaysRejectsUnsafeStorage(t *testing.T) {
	for _, mode := range []string{"directory symlink", "overlay symlink", "shared path", "shared hardlink", "shared symlink", "base alias", "invalid uid"} {
		t.Run(mode, func(t *testing.T) {
			base, root := autoCOWTestStorage(t)
			uid := "guest"
			blocks, _, err := PrepareAutoCOW(uid, []string{base, base}, false)
			if err != nil {
				t.Fatal(err)
			}
			paths := BlockStoragePaths(blocks)
			first, second := paths[1], paths[3]
			protected := []string{base}
			switch mode {
			case "directory symlink":
				moved := filepath.Join(root, "elsewhere")
				if err := os.Rename(filepath.Join(root, uid), moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, filepath.Join(root, uid)); err != nil {
					t.Fatal(err)
				}
			case "overlay symlink", "base alias":
				if err := os.Remove(second); err != nil {
					t.Fatal(err)
				}
				link := os.Symlink
				if mode == "base alias" {
					link = os.Link
				}
				if err := link(base, second); err != nil {
					t.Fatal(err)
				}
			case "shared path":
				protected = append(protected, second)
			case "shared hardlink", "shared symlink":
				alias := filepath.Join(t.TempDir(), "alias")
				link := os.Link
				if mode == "shared symlink" {
					link = os.Symlink
				}
				if err := link(second, alias); err != nil {
					t.Fatal(err)
				}
				protected = append(protected, alias)
			case "invalid uid":
				uid = "../guest"
			}
			if err := RemoveVMOverlays(uid, blocks, protected); err == nil {
				t.Fatal("unsafe deletion accepted")
			}
			for _, path := range []string{base, first, second} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("validation must precede all deletions; %s: %v", path, err)
				}
			}
		})
	}
}

func TestRemoveCatalogVMOverlay(t *testing.T) {
	base, root := autoCOWTestStorage(t)
	configuredStorage.images = filepath.Dir(base)
	spec, err := EncodeBaseDiskCOWSpec(base, "catalog")
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveVMOverlays("catalog", []string{spec}, []string{base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "catalog")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("catalog storage remains: %v", err)
	}
	if _, err := os.Stat(base); err != nil {
		t.Fatalf("catalog base was removed: %v", err)
	}
}
