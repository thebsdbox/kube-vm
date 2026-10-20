package builder

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func tarArchive(t *testing.T, headers []*tar.Header) *bytes.Reader {
	t.Helper()
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, header := range headers {
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := tw.Write(bytes.Repeat([]byte("x"), int(header.Size))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(archive.Bytes())
}

func TestExtractTarPreservesMetadata(t *testing.T) {
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, "home/ubuntu"), 0o755); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	if os.Geteuid() == 0 {
		uid, gid = 1000, 1000
	}
	headers := []*tar.Header{
		{Name: "home/ubuntu/", Typeflag: tar.TypeDir, Mode: 0o750, Uid: uid, Gid: gid},
		{Name: "home/ubuntu/profile", Typeflag: tar.TypeReg, Mode: 0o644, Uid: uid, Gid: gid, Size: 3},
		{Name: "usr/bin/sudo", Typeflag: tar.TypeReg, Mode: 0o4755, Size: 4},
		{Name: "usr/bin/group-tool", Typeflag: tar.TypeReg, Mode: 0o2755, Size: 2},
		{Name: "usr/bin/sudo-link", Typeflag: tar.TypeLink, Linkname: "usr/bin/sudo"},
		{Name: "home/ubuntu/sudo", Typeflag: tar.TypeSymlink, Linkname: "../../usr/bin/sudo", Uid: uid, Gid: gid},
		{Name: "tmp/", Typeflag: tar.TypeDir, Mode: 0o1777},
	}
	if os.Geteuid() != 0 {
		for _, header := range headers {
			header.Uid, header.Gid = uid, gid
		}
	}
	oldMask := syscall.Umask(0o077)
	defer syscall.Umask(oldMask)
	if err := extractTarToDir(tarArchive(t, headers), dest); err != nil {
		t.Fatal(err)
	}
	for _, header := range headers {
		t.Run(header.Name, func(t *testing.T) {
			info, err := os.Lstat(filepath.Join(dest, header.Name))
			if err != nil {
				t.Fatal(err)
			}
			wantMode := header.FileInfo().Mode()
			if header.Typeflag == tar.TypeLink {
				wantMode = os.ModeSetuid | 0o755
			} else if header.Typeflag == tar.TypeSymlink {
				wantMode = os.ModeSymlink | 0o777
			}
			if info.Mode() != wantMode {
				t.Errorf("mode = %v, want %v", info.Mode(), wantMode)
			}
			stat := info.Sys().(*syscall.Stat_t)
			if stat.Uid != uint32(header.Uid) || stat.Gid != uint32(header.Gid) {
				t.Errorf("owner = %d:%d, want %d:%d", stat.Uid, stat.Gid, header.Uid, header.Gid)
			}
			if header.Typeflag == tar.TypeReg {
				data, err := os.ReadFile(filepath.Join(dest, header.Name))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(data, bytes.Repeat([]byte("x"), int(header.Size))) {
					t.Error("file contents changed")
				}
			}
		})
	}
}

func TestExtractTarRestoresDirectoryModesAfterChildren(t *testing.T) {
	dest := t.TempDir()
	// Child-first headers must not cause a read-only parent to be restored first.
	headers := []*tar.Header{
		{Name: "parent/child/", Typeflag: tar.TypeDir, Mode: 0o550, Uid: os.Getuid(), Gid: os.Getgid()},
		{Name: ".", Typeflag: tar.TypeDir, Mode: 0o550, Uid: os.Getuid(), Gid: os.Getgid()},
		{Name: "parent/", Typeflag: tar.TypeDir, Mode: 0o550, Uid: os.Getuid(), Gid: os.Getgid()},
		{Name: "parent/child/file", Typeflag: tar.TypeReg, Mode: 0o644, Uid: os.Getuid(), Gid: os.Getgid(), Size: 1},
	}
	t.Cleanup(func() {
		_ = os.Chmod(dest, 0o755)
		_ = os.Chmod(filepath.Join(dest, "parent"), 0o755)
		_ = os.Chmod(filepath.Join(dest, "parent/child"), 0o755)
	})
	if err := extractTarToDir(tarArchive(t, headers), dest); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".", "parent", "parent/child"} {
		info, err := os.Stat(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o550 {
			t.Errorf("%s mode = %v, want 0550", name, info.Mode())
		}
	}
}

func TestExtractTarRejectsEscapingPaths(t *testing.T) {
	for _, linkType := range []byte{tar.TypeReg, tar.TypeSymlink, tar.TypeLink} {
		t.Run(string(linkType), func(t *testing.T) {
			dest, outside := t.TempDir(), t.TempDir()
			victim := filepath.Join(outside, "victim")
			if err := os.WriteFile(victim, []byte("unchanged"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(dest, "escape")); err != nil {
				t.Fatal(err)
			}
			header := &tar.Header{Typeflag: linkType, Name: "escape/victim", Mode: 0o4755, Uid: os.Getuid(), Gid: os.Getgid(), Linkname: "escape/victim"}
			if linkType == tar.TypeLink {
				header.Name = "hardlink"
			}
			if err := extractTarToDir(tarArchive(t, []*tar.Header{header}), dest); err == nil {
				t.Fatal("expected escaping path to be rejected")
			}
			data, err := os.ReadFile(victim)
			if err != nil || string(data) != "unchanged" {
				t.Fatalf("outside file changed: data=%q, error=%v", data, err)
			}
			info, err := os.Stat(victim)
			if err != nil || info.Mode() != 0o600 {
				t.Fatalf("outside permissions changed: info=%v, error=%v", info, err)
			}
		})
	}
}
