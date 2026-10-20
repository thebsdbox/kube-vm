package diskimage

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/diskfs/go-diskfs/filesystem/ext4"
	"golang.org/x/crypto/ssh"
)

func TestParseSSHAccess(t *testing.T) {
	for _, value := range []any{
		"secret", []any{}, map[string]any{}, map[string]any{"user": nil},
		map[string]any{"user": 1}, map[string]any{"home": true},
		map[string]any{"user": "alice", "secret": "contents"},
		map[string]any{"user": "-secret"}, map[string]any{"user": "a\nsecret"},
		map[string]any{"home": "/"}, map[string]any{"home": "/home/../secret"},
		map[string]any{"home": "relative"}, map[string]any{"home": "/home/secret\n"},
	} {
		if _, err := ParseSSHAccess(value); err == nil {
			t.Fatalf("accepted invalid request %#v", value)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "contents") {
			t.Fatalf("request contents leaked: %v", err)
		}
	}
	if access, err := ParseSSHAccess(nil); err != nil || access != nil {
		t.Fatalf("nil should not opt in: %v, %v", access, err)
	}
	for _, access := range []SSHAccess{{User: "root"}, {Home: "/srv/alice"}, {User: "alice", Home: "/srv/alice"}} {
		got, err := ParseSSHAccess(access)
		if err != nil || *got != access {
			t.Fatalf("valid request rejected: %v, %v", got, err)
		}
	}
}

func sshTestKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(key))
}

func sshDebug(t *testing.T, base string, commands ...string) {
	t.Helper()
	debugfs, err := exec.LookPath("debugfs")
	if err != nil {
		t.Skip("debugfs is required for SSH integration tests")
	}
	cmd := exec.Command(debugfs, "-w", base)
	cmd.Stdin = strings.NewReader(strings.Join(commands, "\n") + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v: %s", err, out)
	}
}

func sshBase(t *testing.T, home, passwd string) string {
	t.Helper()
	base := makeBase(t, "4096")
	source := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(source, []byte(passwd), 0o600); err != nil {
		t.Fatal(err)
	}
	sshDebug(t, base, "mkdir /etc", "write "+source+" /etc/passwd")
	current := ""
	for _, component := range strings.Split(strings.TrimPrefix(home, "/"), "/") {
		current = path.Join(current, component)
		sshDebug(t, base, "mkdir /"+current)
	}
	return base
}

func TestProvisionWithSSHAccountsAndAppend(t *testing.T) {
	for _, tc := range []struct {
		name, user, home string
		uid, gid         uint32
		access           SSHAccess
		existing         bool
	}{
		{"root", "root", "/root", 0, 0, SSHAccess{User: "root"}, false},
		{"nonroot", "alice", "/home/alice", 1234, 2345, SSHAccess{User: "alice"}, false},
		{"home-only", "alice", "/srv/custom/home", 1234, 2345, SSHAccess{Home: "/srv/custom/home"}, true},
		{"large-existing", "alice", "/home/alice", 1234, 2345, SSHAccess{User: "alice", Home: "/home/alice"}, true},
		{"empty-existing", "alice", "/home/alice", 1234, 2345, SSHAccess{User: "alice"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			passwd := tc.user + ":x:" + uintString(tc.uid) + ":" + uintString(tc.gid) + ":User:" + tc.home + ":/bin/sh\n"
			base := sshBase(t, tc.home, passwd)
			oldKey := "restrict ssh-ed25519 existing-key existing-comment"
			if tc.name == "large-existing" {
				oldKey = strings.Repeat(oldKey+"\n", 120)
			}
			if tc.name == "empty-existing" {
				oldKey = ""
			}
			if tc.existing {
				source := filepath.Join(t.TempDir(), "authorized_keys")
				if err := os.WriteFile(source, []byte(oldKey), 0o600); err != nil {
					t.Fatal(err)
				}
				sshDebug(t, base, "mkdir "+tc.home+"/.ssh", "write "+source+" "+tc.home+"/.ssh/authorized_keys")
			}
			before := imageHash(t, base)
			overlay := filepath.Join(t.TempDir(), "vm.overlay")
			public := sshTestKey(t)
			username, err := ProvisionWithSSH(base, overlay, []Entry{{Path: "/other-file", Data: []byte("ordinary"), Mode: 0o600}}, tc.access, public)
			if err != nil || username != tc.user {
				t.Fatalf("provisioning: username=%q err=%v", username, err)
			}
			if imageHash(t, base) != before {
				t.Fatal("base image was changed")
			}
			merged := openMerged(t, base, overlay)
			filesystem, err := ext4.Read(merged, 64<<20, 0, 512)
			if err != nil {
				t.Fatal(err)
			}
			defer filesystem.Close()
			data, err := filesystem.ReadFile(strings.TrimPrefix(tc.home, "/") + "/.ssh/authorized_keys")
			want := public
			if tc.existing {
				want = oldKey
				if want != "" && !strings.HasSuffix(want, "\n") {
					want += "\n"
				}
				want += public
			}
			if err != nil || string(data) != want {
				t.Fatalf("authorized keys not preserved/appended: %q: %v", data, err)
			}
			for _, name := range []string{tc.home, tc.home + "/.ssh", tc.home + "/.ssh/authorized_keys"} {
				info, err := filesystem.Stat(name)
				if err != nil {
					t.Fatal(err)
				}
				mode := os.FileMode(0o700)
				if !info.IsDir() {
					mode = 0o600
				}
				stat := info.Sys().(*ext4.StatT)
				if info.Mode().Perm() != mode || stat.UID != tc.uid || stat.GID != tc.gid {
					t.Fatalf("wrong guest ownership/mode for %s: %#v %o", name, stat, info.Mode())
				}
			}
			list, err := filesystem.ReadDir(strings.TrimPrefix(tc.home, "/") + "/.ssh")
			if err != nil || len(list) != 1 || list[0].Name() != "authorized_keys" {
				t.Fatalf("unexpected SSH files (private keys must never be installed): %v %v", list, err)
			}
			parent, err := filesystem.Stat(path.Dir(tc.home))
			if err != nil || parent.Sys().(*ext4.StatT).UID != 0 {
				t.Fatal("home ancestor ownership was changed")
			}
			sshCheckFilesystem(t, merged)
		})
	}
}

func uintString(value uint32) string {
	return strconv.FormatUint(uint64(value), 10)
}

func sshCheckFilesystem(t *testing.T, merged *cowBackend) {
	t.Helper()
	checker, err := exec.LookPath("e2fsck")
	if err != nil {
		t.Skip("e2fsck is required for independent filesystem validation")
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
		t.Fatalf("inconsistent merged filesystem: %v\n%s", err, out)
	}
}

func TestProvisionWithSSHRejectsUnsafeTargets(t *testing.T) {
	public := sshTestKey(t)
	emptySource := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(emptySource, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, passwd string
		access       SSHAccess
		commands     []string
		entries      []Entry
	}{
		{name: "unknown", access: SSHAccess{User: "missing"}},
		{name: "mismatch", access: SSHAccess{User: "alice", Home: "/other"}},
		{name: "malformed", passwd: "alice:x:not-a-uid:1::/home/alice:/bin/sh\n"},
		{name: "ambiguous-home", passwd: "alice:x:1:1::/home/alice:/bin/sh\nbob:x:2:2::/home/alice:/bin/sh\n", access: SSHAccess{Home: "/home/alice"}},
		{name: "home-symlink", commands: []string{"rmdir /home/alice", "symlink /home/alice /root"}},
		{name: "ancestor-symlink", commands: []string{"rmdir /home/alice", "rmdir /home", "symlink /home /root"}},
		{name: "ssh-symlink", commands: []string{"symlink /home/alice/.ssh /root"}},
		{name: "key-symlink", commands: []string{"mkdir /home/alice/.ssh", "symlink /home/alice/.ssh/authorized_keys /etc/passwd"}},
		{name: "special", commands: []string{"mkdir /home/alice/.ssh", "cd /home/alice/.ssh", "mknod authorized_keys p"}},
		{name: "home-xattr", commands: []string{"ea_set /home/alice security.test value"}},
		{name: "home-special-mode", commands: []string{"set_inode_field /home/alice mode 042777"}},
		{name: "key-xattr", commands: []string{"mkdir /home/alice/.ssh", "ln /etc/passwd /home/alice/.ssh/authorized_keys", "ea_set /home/alice/.ssh/authorized_keys security.test value"}},
		{name: "unwritten-key-extent", commands: []string{
			"mkdir /home/alice/.ssh",
			"write " + emptySource + " /home/alice/.ssh/authorized_keys",
			"fallocate /home/alice/.ssh/authorized_keys 0 0",
			"set_inode_field /home/alice/.ssh/authorized_keys size 4096",
		}},
		{name: "key-hardlink", commands: []string{"mkdir /home/alice/.ssh", "ln /etc/passwd /home/alice/.ssh/authorized_keys", "set_inode_field /etc/passwd links_count 2"}},
		{name: "ssh-directory-collision", entries: []Entry{{Path: "/home/alice/.ssh", Directory: true}}},
		{name: "ssh-key-collision", entries: []Entry{{Path: "/home/alice/.ssh/authorized_keys"}}},
		{name: "home-collision", entries: []Entry{{Path: "/home/alice", Directory: true}}},
		{name: "byte-limit", entries: []Entry{{Path: "/large", Data: bytes.Repeat([]byte("x"), MaxProvisionBytes)}}},
		{name: "entry-limit", entries: manySSHEntries()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			passwd := tc.passwd
			if passwd == "" {
				passwd = "alice:x:1234:2345::/home/alice:/bin/sh\n"
			}
			access := tc.access
			if access == (SSHAccess{}) {
				access.User = "alice"
			}
			base := sshBase(t, "/home/alice", passwd)
			sshDebug(t, base, tc.commands...)
			before := imageHash(t, base)
			overlay := filepath.Join(t.TempDir(), "vm.overlay")
			_, err := ProvisionWithSSH(base, overlay, tc.entries, access, public)
			if err == nil {
				t.Fatal("unsafe request accepted")
			}
			if tc.name == "unwritten-key-extent" && !strings.Contains(err.Error(), "unwritten") {
				t.Fatalf("fixture did not exercise the raw unwritten extent guard: %v", err)
			}
			if imageHash(t, base) != before {
				t.Fatal("failed provisioning changed base")
			}
			if _, err := os.Lstat(overlay); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed provisioning retained overlay")
			}
		})
	}
}

func TestSSHFileExtentGuard(t *testing.T) {
	raw := make([]byte, 256)
	binary.LittleEndian.PutUint32(raw[32:], 0x80000)
	binary.LittleEndian.PutUint16(raw[40:], 0xf30a)
	binary.LittleEndian.PutUint16(raw[42:], 1)
	binary.LittleEndian.PutUint16(raw[44:], 4)
	binary.LittleEndian.PutUint16(raw[56:], 1)
	if err := checkSSHFileExtents(raw, 4096, 4096); err != nil {
		t.Fatalf("valid initialized leaf rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		offset int
		value  uint16
	}{
		{"unwritten", 56, 0x8001},
		{"tree-depth", 46, 1},
		{"invalid-count", 42, 5},
		{"invalid-capacity", 44, 5},
		{"invalid-magic", 40, 0},
		{"zero-length", 56, 0},
		{"sparse", 52, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := bytes.Clone(raw)
			binary.LittleEndian.PutUint16(invalid[tc.offset:], tc.value)
			if err := checkSSHFileExtents(invalid, 4096, 4096); err == nil {
				t.Fatal("unsafe extent layout accepted")
			}
		})
	}
}

func TestProvisionWithSSHOwnershipBounds(t *testing.T) {
	public := sshTestKey(t)
	for _, tc := range []struct {
		name, uid, gid string
		valid          bool
	}{
		{"signed-32-max", "2147483647", "2147483647", true},
		{"uid-unsigned-32-max", "4294967295", "1", strconv.IntSize == 64},
		{"gid-unsigned-32-max", "1", "4294967295", strconv.IntSize == 64},
		{"uid-unsigned-32-overflow", "4294967296", "1", false},
		{"gid-unsigned-32-overflow", "1", "4294967296", false},
		{"negative-uid", "-1", "1", false},
		{"negative-gid", "1", "-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := sshBase(t, "/home/alice", "alice:x:"+tc.uid+":"+tc.gid+"::/home/alice:/bin/sh\n")
			before := imageHash(t, base)
			overlay := filepath.Join(t.TempDir(), "vm.overlay")
			_, err := ProvisionWithSSH(base, overlay, nil, SSHAccess{User: "alice"}, public)
			if (err == nil) != tc.valid {
				t.Fatalf("ownership validation on %d-bit target: %v", strconv.IntSize, err)
			}
			if imageHash(t, base) != before {
				t.Fatal("ownership validation modified base")
			}
			if !tc.valid {
				if _, err := os.Lstat(overlay); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("rejected ownership retained overlay")
				}
				return
			}
			merged := openMerged(t, base, overlay)
			filesystem, err := ext4.Read(merged, 64<<20, 0, 512)
			if err != nil {
				t.Fatal(err)
			}
			defer filesystem.Close()
			info, err := filesystem.Stat("home/alice/.ssh/authorized_keys")
			if err != nil {
				t.Fatal(err)
			}
			stat := info.Sys().(*ext4.StatT)
			if uintString(stat.UID) != tc.uid || uintString(stat.GID) != tc.gid {
				t.Fatal("guest ownership was truncated")
			}
		})
	}
}

func TestProvisionWithSSHNewAncestorsRemainRootOwned(t *testing.T) {
	base := sshBase(t, "/fixture", "alice:x:1234:2345::/srv/custom/alice:/bin/sh\n")
	overlay := filepath.Join(t.TempDir(), "vm.overlay")
	_, err := ProvisionWithSSH(base, overlay, []Entry{
		{Path: "/srv/ordinary/file", Mode: 0o600, UID: 3000, GID: 3001},
	}, SSHAccess{User: "alice"}, sshTestKey(t))
	if err != nil {
		t.Fatal(err)
	}
	merged := openMerged(t, base, overlay)
	filesystem, err := ext4.Read(merged, 64<<20, 0, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer filesystem.Close()
	for _, name := range []string{"srv", "srv/custom"} {
		info, err := filesystem.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*ext4.StatT)
		if stat.UID != 0 || stat.GID != 0 || info.Mode().Perm() != 0o755 {
			t.Fatalf("new SSH ancestor %s is not root owned 0755: %#v %o", name, stat, info.Mode())
		}
	}
	sshCheckFilesystem(t, merged)
}

func manySSHEntries() []Entry {
	entries := make([]Entry, MaxProvisionEntries)
	for i := range entries {
		entries[i].Path = "/file-" + strconv.Itoa(i)
	}
	return entries
}
