package main

import (
	"bytes"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/pkg/diskimage"
)

func TestProvisionDiskValidation(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, []byte("private file contents"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "symlink")
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	parentLink := filepath.Join(dir, "linked-directory")
	if err := os.Symlink(dir, parentLink); err != nil {
		t.Fatal(err)
	}
	oldProvision := provisionDisk
	provisionDisk = func(string, string, []diskimage.Entry) error {
		t.Fatal("invalid flags must not reach provisioning")
		return nil
	}
	t.Cleanup(func() { provisionDisk = oldProvision })
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing base", []string{"--overlay", "out", "--directory", "/root"}, "required flag"},
		{"missing overlay", []string{"--base", "base", "--directory", "/root"}, "required flag"},
		{"empty base", []string{"--base", "", "--overlay", "out", "--directory", "/root"}, "must not be empty"},
		{"empty overlay", []string{"--base", "base", "--overlay", "", "--directory", "/root"}, "must not be empty"},
		{"no entries", nil, "at least one"},
		{"positional args", []string{"unexpected"}, "unknown command"},
		{"negative uid", []string{"--directory", "/root", "--owner-uid", "-1"}, "unsigned 32-bit"},
		{"negative gid", []string{"--directory", "/root", "--owner-gid", "-1"}, "unsigned 32-bit"},
		{"uid overflow", []string{"--directory", "/root", "--owner-uid", "4294967296"}, "unsigned 32-bit"},
		{"invalid uid", []string{"--directory", "/root", "--owner-uid", "abc"}, "invalid argument"},
		{"invalid file mode", []string{"--directory", "/root", "--file-mode", "0888"}, "--file-mode"},
		{"invalid directory mode", []string{"--directory", "/root", "--directory-mode", "hello"}, "--directory-mode"},
		{"special mode", []string{"--directory", "/root", "--file-mode", "4755"}, "--file-mode"},
		{"missing mapping", []string{"--file", source}, "HOST=GUEST"},
		{"empty host", []string{"--file", "=/root/key"}, "HOST=GUEST"},
		{"empty guest", []string{"--file", source + "="}, "HOST=GUEST"},
		{"missing source", []string{"--file", filepath.Join(dir, "missing") + "=/key"}, "inspect --file source"},
		{"directory source", []string{"--file", dir + "=/key"}, "regular file"},
		{"symlink source", []string{"--file", link + "=/key"}, "regular file"},
		{"symlink ancestor", []string{"--file", filepath.Join(parentLink, "source") + "=/key"}, "must not traverse symlinks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newProvisionDiskCmd()
			var output bytes.Buffer
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			args := append([]string{"--base", "base", "--overlay", "out"}, tt.args...)
			if tt.name == "missing base" || tt.name == "missing overlay" {
				args = tt.args
			}
			cmd.SetArgs(args)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if strings.Contains(output.String(), "private file contents") || strings.Contains(err.Error(), "private file contents") {
				t.Fatal("file contents leaked")
			}
		})
	}
}

func TestProvisionDiskEntriesAndOutput(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	data := []byte("sensitive\nconfiguration")
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "defaults", true: "explicit"}[explicit], func(t *testing.T) {
			oldProvision := provisionDisk
			defer func() { provisionDisk = oldProvision }()
			fileMode, directoryMode := os.FileMode(0600), os.FileMode(0700)
			ownerUID, ownerGID := 0, 0
			args := []string{"provision-disk", "--base", "base.ext4", "--overlay", "new.overlay",
				"--file", source + "=/root/.ssh/key", "--directory", "/root/.ssh",
				"--file", source + "=/etc/config,one=two", "--directory", "/etc/config.d"}
			if explicit {
				fileMode, directoryMode, ownerUID, ownerGID = 0640, 0750, 1001, 1002
				args = append(args, "--file-mode", "640", "--directory-mode", "0o750", "--owner-uid", "1001", "--owner-gid", "1002")
			}
			called := false
			provisionDisk = func(base, overlay string, entries []diskimage.Entry) error {
				called = true
				if base != "base.ext4" || overlay != "new.overlay" {
					t.Fatalf("unexpected paths: %q, %q", base, overlay)
				}
				want := []diskimage.Entry{
					{Path: "/root/.ssh", Directory: true, Mode: directoryMode, UID: ownerUID, GID: ownerGID},
					{Path: "/etc/config.d", Directory: true, Mode: directoryMode, UID: ownerUID, GID: ownerGID},
					{Path: "/root/.ssh/key", Data: data, Mode: fileMode, UID: ownerUID, GID: ownerGID},
					{Path: "/etc/config,one=two", Data: data, Mode: fileMode, UID: ownerUID, GID: ownerGID},
				}
				if !reflect.DeepEqual(entries, want) {
					t.Fatal("provisioned entries do not match expected paths, data, modes, ownership, or ordering")
				}
				return nil
			}
			oldDial := controlDial
			controlDial = nil // Offline provisioning must never dial the daemon.
			defer func() { controlDial = oldDial }()
			cmd := newRootCmd()
			var output bytes.Buffer
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called || output.String() != "new.overlay\n" {
				t.Fatalf("called = %t, output was not exactly the overlay path", called)
			}
		})
	}
}

func TestProvisionDiskExt4(t *testing.T) {
	mkfs, err := exec.LookPath("mkfs.ext4")
	if err != nil {
		t.Skip("mkfs.ext4 not available")
	}
	dir := t.TempDir()
	base, overlay := filepath.Join(dir, "base.ext4"), filepath.Join(dir, "disk.overlay")
	f, err := os.Create(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(32 << 20); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(mkfs, "-q", "-F", base).CombinedOutput(); err != nil {
		t.Fatalf("mkfs.ext4: %v: %s", err, output)
	}
	before, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0400); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, []byte("sensitive payload"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := newRootCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"provision-disk", "--base", base, "--overlay", overlay,
		"--directory", "/root/.ssh", "--file", source + "=/root/.ssh/authorized_keys"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if output.String() != overlay+"\n" {
		t.Fatal("output was not exactly the overlay path")
	}
	info, err := os.Stat(overlay)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 || info.Size() == 0 {
		t.Fatalf("overlay mode = %o, size = %d", info.Mode().Perm(), info.Size())
	}
	after, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("base image changed")
	}
	overlayBefore, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	cmd = newProvisionDiskCmd()
	output.Reset()
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"--base", base, "--overlay", overlay, "--directory", "/private"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "exist") {
		t.Fatalf("existing overlay error = %v", err)
	}
	overlayAfter, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(overlayBefore, overlayAfter) {
		t.Fatal("existing overlay changed")
	}
}
