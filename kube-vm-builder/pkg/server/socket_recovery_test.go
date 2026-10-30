package server

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplicitStaleSocketRecovery(t *testing.T) {
	path := filepath.Join(privateDir(t), "builder.sock")
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(path); err == nil || !strings.Contains(err.Error(), "--remove-stale-socket") || !strings.Contains(err.Error(), path) {
		t.Fatalf("stale socket error = %v", err)
	}
	if err := RemoveStaleSocket(path); err != nil {
		t.Fatal(err)
	}
	listener, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 {
		t.Fatalf("recovered socket mode = %v", info.Mode())
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("recovered socket is unreachable: %v", err)
	}
	_ = conn.Close()
}

func TestStaleRecoveryRefusesLiveSocket(t *testing.T) {
	path := filepath.Join(privateDir(t), "builder.sock")
	listener, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(path); err == nil || !strings.Contains(err.Error(), "already accepting connections") {
		t.Fatalf("live socket error = %v", err)
	}
	if err := RemoveStaleSocket(path); err == nil || !strings.Contains(err.Error(), "already accepting connections") {
		t.Fatalf("live socket removal error = %v", err)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("live socket was removed/replaced: %v", err)
	}
}

func TestStaleRecoveryRefusesFilesSymlinksAndDatagramSockets(t *testing.T) {
	dir := privateDir(t)
	file := filepath.Join(dir, "regular")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	datagram := filepath.Join(dir, "datagram.sock")
	listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: datagram, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, path := range []string{file, link, dir, datagram} {
		if err := RemoveStaleSocket(path); err == nil {
			t.Errorf("removed non-stale entry %q", path)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("protected entry %q changed: %v", path, err)
		}
	}
	if content, err := os.ReadFile(file); err != nil || string(content) != "keep" {
		t.Fatalf("regular file changed: %q, %v", content, err)
	}
	if err := RemoveStaleSocket(filepath.Join(dir, "absent.sock")); err != nil {
		t.Fatalf("absent socket should be harmless: %v", err)
	}
	if err := RemoveStaleSocket("relative.sock"); err == nil {
		t.Fatal("accepted relative path")
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if err := RemoveStaleSocket(filepath.Join(dir, "absent.sock")); err == nil {
		t.Fatal("accepted unsafe parent")
	}
}
