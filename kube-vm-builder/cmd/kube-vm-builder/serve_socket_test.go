package main

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sharedconfig "kube-vm-builder/pkg/config"
)

func TestServeStaleSocketRecoveryIsExplicit(t *testing.T) {
	base, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := sharedconfig.Load(filepath.Join(base, ".missing-socket-test-config"), false, false); err == nil {
			break
		}
		if filepath.Dir(base) == base {
			t.Fatal("no secure test directory")
		}
		base = filepath.Dir(base)
	}
	dir, err := os.MkdirTemp(base, ".socket-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "builder.sock")
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	imageDir := filepath.Join(dir, "images")
	if err := os.Mkdir(imageDir, 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--http=", "--socket=" + path, "--work-dir=" + filepath.Join(dir, "work"), "--image-dir=" + imageDir}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := newServe()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(ctx); err == nil || !strings.Contains(err.Error(), "--remove-stale-socket") {
		t.Fatalf("default startup error = %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("default startup removed stale socket: %v", err)
	}
	cmd = newServe()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append(args, "--remove-stale-socket"))
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("explicit recovery startup: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("clean shutdown left socket: %v", err)
	}
}
