package diskimage

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diskfs/go-diskfs/backend"
	"github.com/diskfs/go-diskfs/filesystem/ext4"

	"kube-vm/virtio"
)

func makeBase(t *testing.T, blockSize string) string {
	t.Helper()
	mkfs, err := exec.LookPath("mkfs.ext4")
	if err != nil {
		t.Skip("mkfs.ext4 is required for ext4 integration tests")
	}
	base := filepath.Join(t.TempDir(), "base.img")
	f, err := os.Create(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(mkfs, "-q", "-F", "-b", blockSize,
		"-E", "lazy_itable_init=0,lazy_journal_init=0", base).CombinedOutput(); err != nil {
		t.Fatalf("mkfs.ext4: %v\n%s", err, out)
	}
	return base
}

func openMerged(t *testing.T, basePath, overlayPath string) *cowBackend {
	t.Helper()
	base, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { base.Close() })
	info, err := base.Stat()
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := os.OpenFile(overlayPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { overlay.Close() })
	storage, err := virtio.OpenCOWStorage(&virtio.FileStorage{File: base}, overlay)
	if err != nil {
		t.Fatal(err)
	}
	b, err := newBackend(storage, info)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func imageHash(t *testing.T, name string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestProvisionPersistsFilesAndMetadata(t *testing.T) {
	for _, blockSize := range []string{"1024", "4096"} {
		t.Run(blockSize, func(t *testing.T) {
			base := makeBase(t, blockSize)
			before := imageHash(t, base)
			if err := os.Chmod(base, 0o400); err != nil {
				t.Fatal(err)
			}
			overlay := filepath.Join(t.TempDir(), "vm.overlay")
			payload := bytes.Repeat([]byte("test provisioning data\n"), 700)
			entries := []Entry{
				{Path: "/root/.ssh", Directory: true, Mode: 0o700, UID: 1000, GID: 1001},
				{Path: "/root/.ssh/id_test", Data: payload, Mode: 0o600, UID: 1000, GID: 1001},
				{Path: "/root/.ssh/empty", Mode: 0o640, UID: 1000, GID: 1001},
			}
			for i := 0; i < 80; i++ {
				entries = append(entries, Entry{
					Path: fmt.Sprintf("/root/.ssh/additional-file-with-a-long-name-for-directory-growth-%03d", i),
					Mode: 0o600, UID: 1000, GID: 1001,
				})
			}
			if err := Provision(base, overlay, entries); err != nil {
				t.Fatal(err)
			}
			if imageHash(t, base) != before {
				t.Fatal("base image was modified")
			}
			info, err := os.Stat(overlay)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("overlay permissions: %v, %v", info, err)
			}
			merged := openMerged(t, base, overlay)
			filesystem, err := ext4.Read(merged, 64<<20, 0, 512)
			if err != nil {
				t.Fatal(err)
			}
			defer filesystem.Close()
			got, err := filesystem.ReadFile("root/.ssh/id_test")
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("persisted contents mismatch: %v", err)
			}
			for _, entry := range entries {
				info, err := filesystem.Stat(strings.TrimPrefix(entry.Path, "/"))
				if err != nil {
					t.Fatal(err)
				}
				stat := info.Sys().(*ext4.StatT)
				if info.Mode().Perm() != entry.Mode || stat.UID != uint32(entry.UID) || stat.GID != uint32(entry.GID) {
					t.Errorf("%s: mode=%o uid=%d gid=%d", entry.Path, info.Mode().Perm(), stat.UID, stat.GID)
				}
			}
			checkMergedFilesystem(t, merged)
		})
	}
}

func checkMergedFilesystem(t *testing.T, merged *cowBackend) {
	t.Helper()
	checker, err := exec.LookPath("e2fsck")
	if err != nil {
		t.Skip("e2fsck is required for independent filesystem validation")
	}
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required for independent metadata validation")
	}
	image := filepath.Join(t.TempDir(), "merged.img")
	f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(f, io.NewSectionReader(merged, 0, merged.info.Size()))
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(checker, "-fn", image).CombinedOutput(); err != nil {
		t.Fatalf("merged filesystem is inconsistent: %v\n%s", err, out)
	}
	out, err := exec.Command(debugfs, "-R", "stat /root/.ssh/id_test", image).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "0600") || !strings.Contains(string(out), "1000") {
		t.Fatalf("independent inode check: %v\n%s", err, out)
	}
}

func TestProvisionRejectsInvalidEntries(t *testing.T) {
	for _, entry := range []Entry{
		{Path: "relative"},
		{Path: "/"},
		{Path: "/a/../b"},
		{Path: "/a//b"},
		{Path: "/a/"},
		{Path: "/a\x00b"},
		{Path: "/" + strings.Repeat("a", 256)},
		{Path: "/a", UID: -1},
		{Path: "/a", GID: -1},
		{Path: "/a", Mode: os.ModeSetuid | 0o600},
		{Path: "/a", Directory: true, Data: []byte("not a directory")},
	} {
		t.Run(entry.Path, func(t *testing.T) {
			if err := validateEntry(entry); err == nil {
				t.Fatal("invalid entry accepted")
			}
		})
	}
	if err := validateEntry(Entry{Path: "/valid/path", Mode: 0o600, UID: 1000, GID: 1001}); err != nil {
		t.Fatalf("valid entry rejected: %v", err)
	}
	if err := Provision("missing", "missing", nil); err == nil {
		t.Fatal("empty entries accepted")
	}
	if err := Provision("missing", "missing", []Entry{{Path: "/a"}, {Path: "/a"}}); err == nil {
		t.Fatal("duplicate targets accepted")
	}
}

func TestProvisionDoesNotReplaceExistingOverlay(t *testing.T) {
	base := makeBase(t, "4096")
	overlay := filepath.Join(t.TempDir(), "existing")
	original := []byte("existing overlay must not change")
	if err := os.WriteFile(overlay, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Provision(base, overlay, []Entry{{Path: "/new", Mode: 0o600}}); err == nil {
		t.Fatal("existing overlay accepted")
	}
	got, err := os.ReadFile(overlay)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("existing overlay modified: %v", err)
	}
}

func TestProvisionPreservesExistingParents(t *testing.T) {
	base := makeBase(t, "4096")
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required to prepare a parent directory")
	}
	if out, err := exec.Command(debugfs, "-w", "-R", "mkdir /existing", base).CombinedOutput(); err != nil {
		t.Fatalf("prepare parent: %v\n%s", err, out)
	}
	overlay := filepath.Join(t.TempDir(), "vm.overlay")
	if err := Provision(base, overlay, []Entry{
		{Path: "/existing/new/child", Data: []byte("test"), Mode: 0o600, UID: 1000, GID: 1001},
	}); err != nil {
		t.Fatal(err)
	}
	merged := openMerged(t, base, overlay)
	filesystem, err := ext4.Read(merged, 64<<20, 0, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer filesystem.Close()
	for _, test := range []struct {
		name string
		mode os.FileMode
		uid  uint32
		gid  uint32
	}{
		{"existing", 0o755, 0, 0},
		{"existing/new", 0o700, 1000, 1001},
	} {
		info, err := filesystem.Stat(test.name)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*ext4.StatT)
		if info.Mode().Perm() != test.mode || stat.UID != test.uid || stat.GID != test.gid {
			t.Errorf("%s: mode=%o uid=%d gid=%d", test.name, info.Mode().Perm(), stat.UID, stat.GID)
		}
	}
}

func TestProvisionRejectsDirectoryXattrs(t *testing.T) {
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required to prepare extended attributes")
	}
	for _, test := range []struct {
		directory bool
		value     string
	}{
		{false, "preserve-me"},
		{true, "preserve-me"},
		{false, `""`},
		{true, `""`},
	} {
		t.Run(fmt.Sprintf("%t-%s", test.directory, test.value), func(t *testing.T) {
			base := makeBase(t, "4096")
			for _, command := range []string{"mkdir /existing", "ea_set /existing user.test " + test.value} {
				if out, err := exec.Command(debugfs, "-w", "-R", command, base).CombinedOutput(); err != nil {
					t.Fatalf("prepare xattrs: %v\n%s", err, out)
				}
			}
			overlay := filepath.Join(t.TempDir(), "failed.overlay")
			entry := Entry{Path: "/existing/child", Mode: 0o600}
			if test.directory {
				entry = Entry{Path: "/existing", Directory: true, Mode: 0o700}
			}
			err := Provision(base, overlay, []Entry{entry})
			if err == nil || !strings.Contains(err.Error(), "extended attributes") {
				t.Fatalf("xattr directory error = %v", err)
			}
			if _, err := os.Stat(overlay); !os.IsNotExist(err) {
				t.Fatal("failed overlay not removed")
			}
		})
	}
}

func TestProvisionRejectsPreallocatedDirectoryWrites(t *testing.T) {
	base := makeBase(t, "4096")
	overlay := filepath.Join(t.TempDir(), "failed.overlay")
	err := Provision(base, overlay, []Entry{{Path: "/lost+found/child", Mode: 0o600}})
	if err == nil || !strings.Contains(err.Error(), "preallocated") {
		t.Fatalf("preallocated directory error = %v", err)
	}
	if _, err := os.Stat(overlay); !os.IsNotExist(err) {
		t.Fatal("failed overlay not removed")
	}
}

func TestProvisionRejectsUninitializedBitmapAllocation(t *testing.T) {
	base := makeBase(t, "1024")
	overlay := filepath.Join(t.TempDir(), "failed.overlay")
	err := Provision(base, overlay, []Entry{
		{Path: "/large-file", Data: make([]byte, 10<<20), Mode: 0o600},
	})
	if err == nil || !strings.Contains(err.Error(), "uninitialized ext4 bitmap") {
		t.Fatalf("uninitialized bitmap error = %v", err)
	}
	if _, err := os.Stat(overlay); !os.IsNotExist(err) {
		t.Fatal("failed overlay not removed")
	}
}

func TestProvisionRemovesFailedOverlay(t *testing.T) {
	base := makeBase(t, "4096")
	before := imageHash(t, base)
	overlay := filepath.Join(t.TempDir(), "failed.overlay")
	err := Provision(base, overlay, []Entry{
		{Path: "/first", Data: []byte("test data"), Mode: 0o600},
		{Path: "/lost+found", Mode: 0o600},
	})
	if err == nil {
		t.Fatal("existing guest target accepted")
	}
	if _, err := os.Stat(overlay); !os.IsNotExist(err) {
		t.Fatalf("failed overlay was not removed: %v", err)
	}
	if imageHash(t, base) != before {
		t.Fatal("failed provisioning modified the base")
	}
}

func TestProvisionRejectsSymlinks(t *testing.T) {
	base := makeBase(t, "4096")
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required to prepare a symlink")
	}
	for _, command := range []string{"symlink /linked /lost+found", "symlink /linkfile /missing"} {
		if out, err := exec.Command(debugfs, "-w", "-R", command, base).CombinedOutput(); err != nil {
			t.Fatalf("prepare symlink: %v\n%s", err, out)
		}
	}
	for _, target := range []string{"/linked/key", "/linkfile"} {
		overlay := filepath.Join(t.TempDir(), "failed.overlay")
		if err := Provision(base, overlay, []Entry{{Path: target, Mode: 0o600}}); err == nil {
			t.Fatalf("symlink path %q accepted", target)
		}
		if _, err := os.Stat(overlay); !os.IsNotExist(err) {
			t.Fatal("failed overlay not removed")
		}
	}
}

func TestProvisionRejectsProtectedDirectories(t *testing.T) {
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required to prepare directory flags")
	}
	for _, flags := range []string{"0x80010", "0x80020"} {
		t.Run(flags, func(t *testing.T) {
			base := makeBase(t, "4096")
			command := "set_inode_field /lost+found flags " + flags
			if out, err := exec.Command(debugfs, "-w", "-R", command, base).CombinedOutput(); err != nil {
				t.Fatalf("prepare directory flags: %v\n%s", err, out)
			}
			overlay := filepath.Join(t.TempDir(), "failed.overlay")
			err := Provision(base, overlay, []Entry{{Path: "/lost+found/new", Mode: 0o600}})
			if err == nil {
				t.Fatal("protected directory accepted")
			}
			if _, err := os.Stat(overlay); !os.IsNotExist(err) {
				t.Fatal("failed overlay not removed")
			}
		})
	}
}

func TestProvisionRejectsIndexedDirectoryWrites(t *testing.T) {
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required to prepare an indexed directory")
	}
	checker, err := exec.LookPath("e2fsck")
	if err != nil {
		t.Skip("e2fsck is required to prepare an indexed directory")
	}
	base := makeBase(t, "1024")
	var commands strings.Builder
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&commands, "mkdir /directory-with-a-long-name-%03d\n", i)
	}
	cmd := exec.Command(debugfs, "-w", base)
	cmd.Stdin = strings.NewReader(commands.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("prepare directories: %v\n%s", err, out)
	}
	out, err := exec.Command(checker, "-fyD", base).CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("index directories: %v\n%s", err, out)
		}
	}
	before := imageHash(t, base)
	overlay := filepath.Join(t.TempDir(), "failed.overlay")
	err = Provision(base, overlay, []Entry{{Path: "/new", Mode: 0o600}})
	if err == nil || !strings.Contains(err.Error(), "indexed") {
		t.Fatalf("indexed parent error = %v", err)
	}
	if _, err := os.Stat(overlay); !os.IsNotExist(err) {
		t.Fatal("failed overlay not removed")
	}
	if imageHash(t, base) != before {
		t.Fatal("indexed base modified")
	}
}

func TestCheckExt4RejectsUnsafeImages(t *testing.T) {
	for _, test := range []struct {
		name   string
		offset int
		value  uint32
	}{
		{"not ext4", 56, 0},
		{"dirty", 58, 0},
		{"needs recovery", 96, 0x40 | 0x4},
		{"external journal", 96, 0x40 | 0x8},
		{"unknown incompat", 96, 0x40 | 0x80000000},
		{"unknown compat", 92, 0x80000000},
		{"unknown ro compat", 100, 0x80000000},
	} {
		t.Run(test.name, func(t *testing.T) {
			image := make([]byte, 2048)
			sb := image[1024:]
			binary.LittleEndian.PutUint16(sb[56:], 0xef53)
			binary.LittleEndian.PutUint16(sb[58:], 1)
			binary.LittleEndian.PutUint32(sb[96:], 0x40)
			binary.LittleEndian.PutUint32(sb[test.offset:], test.value)
			if _, err := checkExt4(bytes.NewReader(image)); err == nil {
				t.Fatal("unsafe filesystem accepted")
			}
		})
	}
}

func TestBackendExposesLogicalDisk(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	data := bytes.Repeat([]byte("a"), 8192)
	if err := os.WriteFile(base, data, 0o400); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay")
	if err := os.WriteFile(overlay, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b := openMerged(t, base, overlay)
	w, err := b.Writable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("secret-test-data"), 4090); err != nil {
		t.Fatal(err)
	}
	copy(data[4090:], []byte("secret-test-data"))
	got, err := io.ReadAll(b)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("merged read mismatch: %v", err)
	}
	info, err := b.Stat()
	if err != nil || info.Size() != int64(len(data)) {
		t.Fatalf("logical size mismatch: %v", err)
	}
	tail := make([]byte, 20)
	n, err := b.ReadAt(tail, 8182)
	if n != 10 || !errors.Is(err, io.EOF) {
		t.Fatalf("partial EOF: n=%d err=%v", n, err)
	}
	if _, err := b.Sys(); !errors.Is(err, backend.ErrNotSuitable) || b.Path() != "" {
		t.Fatal("backend exposed a raw host file")
	}
	b.blocked = []diskRange{{100, 200}}
	for _, read := range []func() error{
		func() error { _, err := b.ReadAt(make([]byte, 10), 95); return err },
		func() error {
			if _, err := b.Seek(95, io.SeekStart); err != nil {
				return err
			}
			_, err := b.Read(make([]byte, 10))
			return err
		},
		func() error { _, err := b.WriteAt(make([]byte, 10), 195); return err },
	} {
		if err := read(); err == nil || !strings.Contains(err.Error(), "uninitialized") {
			t.Fatalf("bitmap access guard error = %v", err)
		}
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}
