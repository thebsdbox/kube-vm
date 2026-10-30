package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/pkg/diskimage"
)

func resetStartDisks(t *testing.T) {
	t.Helper()
	oldBlocks, oldCOW := blkdev, cowblk
	blkdev, cowblk = nil, nil
	t.Cleanup(func() { blkdev, cowblk = oldBlocks, oldCOW })
}

func TestStartProvisionsClientLocalFiles(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	data := []byte{0, 255, 1, '\n'}
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, diskArgs := range [][]string{
		{"--base-disk", "base.ext4"},
		{"--cow-block", "/base.ext4=/new.overlay"},
	} {
		t.Run(diskArgs[0], func(t *testing.T) {
			resetStartDisks(t)
			oldDial := controlDial
			defer func() { controlDial = oldDial }()
			called := false
			controlDial = func(socket, action string, payload map[string]any) (control.Response, error) {
				called = true
				if action != "start" {
					t.Fatalf("unexpected action %q", action)
				}
				// Exercise actual JSON transport and binary-safe data encoding.
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				var wire map[string]any
				if err := json.Unmarshal(raw, &wire); err != nil {
					t.Fatal(err)
				}
				entries, err := diskimage.ParseEntries(wire["provision"])
				if err != nil || len(entries) != 2 {
					t.Fatalf("start entries: %v", err)
				}
				if !entries[0].Directory || entries[0].Path != "/home/user/.ssh" ||
					entries[0].Mode != 0o750 || entries[0].UID != 1000 || entries[0].GID != 1001 {
					t.Fatal("directory metadata incorrect")
				}
				if !bytes.Equal(entries[1].Data, data) || entries[1].Path != "/home/user/.ssh/key" ||
					entries[1].Mode != 0o640 || entries[1].UID != 1000 || entries[1].GID != 1001 {
					t.Fatal("file data or metadata incorrect")
				}
				return control.Response{OK: true, UID: "new-vm"}, nil
			}
			cmd := newRootCmd()
			args := []string{"start", "--detach", "--directory", "/home/user/.ssh",
				"--file", source + "=/home/user/.ssh/key", "--owner-uid", "1000",
				"--owner-gid", "1001", "--file-mode", "0640", "--directory-mode", "0750"}
			cmd.SetArgs(append(args, diskArgs...))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("start request not sent")
			}
		})
	}
}

func TestStartProvisionValidation(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("test-only-sensitive-contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid provisioning request reached daemon")
		return control.Response{}, nil
	}
	for _, args := range [][]string{
		{"--directory", "/root"},
		{"--directory", "/root", "--base-disk", "base", "--snapshot", "checkpoint"},
		{"--file", source + "=relative", "--base-disk", "base"},
		{"--file", source + "=/file", "--base-disk", "base", "--owner-uid", "-1"},
		{"--file", source + "=/file", "--base-disk", "base", "--file-mode", "4755"},
		{"--file", source, "--base-disk", "base"},
		{"--file", source + "=/file", "--file", source + "=/file", "--base-disk", "base"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			resetStartDisks(t)
			cmd := newRootCmd()
			cmd.SetArgs(append([]string{"start", "--detach"}, args...))
			var output bytes.Buffer
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			err := cmd.Execute()
			if err == nil {
				t.Fatal("invalid start request accepted")
			}
			if strings.Contains(output.String()+err.Error(), "test-only-sensitive-contents") {
				t.Fatal("file contents leaked")
			}
		})
	}
}

func TestStartWithoutProvisioningOmitsContents(t *testing.T) {
	resetStartDisks(t)
	oldDial := controlDial
	defer func() { controlDial = oldDial }()
	controlDial = func(_ string, _ string, payload map[string]any) (control.Response, error) {
		if _, ok := payload["provision"]; ok {
			t.Fatal("ordinary start included provisioning")
		}

		return control.Response{OK: true, UID: "vm"}, nil
	}
	cmd := newRootCmd()
	cmd.SetArgs([]string{"start", "--detach"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateRejectsProvisioningContents(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "control.sock")
	_, err := saveTemplate(socket, "unsafe", map[string]any{
		"provision": []diskimage.RequestEntry{{Path: "/file", Data: []byte("test-only-data")}},
	})
	if err == nil || !strings.Contains(err.Error(), "one-shot") {
		t.Fatalf("template error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(socket), "saved-configs.json")); !os.IsNotExist(err) {
		t.Fatal("provisioning contents were persisted")
	}
}

func TestStartProvisionLimits(t *testing.T) {
	source := filepath.Join(t.TempDir(), "large-source")
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(diskimage.MaxProvisionBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	flags := startProvisionFlags{
		files: []string{source + "=/large"}, fileMode: "0600", directoryMode: "0700",
	}
	if _, err := flags.entries("", "base", nil); err == nil {
		t.Fatal("oversized source accepted")
	}
	flags.files = nil
	flags.directories = make([]string, diskimage.MaxProvisionEntries+1)
	if _, err := flags.entries("", "base", nil); err == nil {
		t.Fatal("too many entries accepted")
	}
}
