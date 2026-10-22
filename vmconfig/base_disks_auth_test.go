package vmconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBaseDiskListingExcludesSignatureSidecars(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"base.ext4", "base.ext4.manifest", "base.ext4.sig", "other.img"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListBaseDisks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "base.ext4"), filepath.Join(dir, "other.img")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selectable bases = %v, want %v", got, want)
	}
}
