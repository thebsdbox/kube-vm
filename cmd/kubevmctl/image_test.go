package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestImageCommandsAreInvocationLocal(t *testing.T) {
	dir := t.TempDir()
	private, public, path := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "image")
	os.WriteFile(path, []byte("image"), 0600)
	run := func(args ...string) error {
		cmd := newImageCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		return cmd.Execute()
	}
	if err := run("keygen", private, public); err != nil {
		t.Fatal(err)
	}
	if err := run("sign", path, "--signing-key", private); err != nil {
		t.Fatal(err)
	}
	if err := run("verify", path, "--trusted-key", public); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "true")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", "")
	if err := run("verify", path, "--trusted-key", public); err != nil {
		t.Fatal("explicit verification key did not work under enforcement:", err)
	}
	if err := run("verify", path); err == nil {
		t.Fatal("trusted keys leaked across invocations")
	}
	if err := run("sign", path); err == nil {
		t.Fatal("signing key leaked across invocations")
	}
	if err := run("keygen", private, public); err == nil {
		t.Fatal("key overwrite allowed")
	}
	info, _ := os.Stat(private)
	if info.Mode().Perm() != 0600 {
		t.Fatal("private key permissions")
	}
	if newBuildDiskCmd().Flags().Lookup("signing-key") == nil {
		t.Fatal("build-disk signing option missing")
	}
}
