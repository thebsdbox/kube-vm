package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/pkg/memorycrypt"
)

func TestMemoryKeyCommandPayloads(t *testing.T) {
	key := bytes.Repeat([]byte{0xa5}, 32)
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	previousDial, previousSocket := controlDial, socketPath
	t.Cleanup(func() { controlDial, socketPath = previousDial, previousSocket })
	socketPath = "test-memory-key.sock"
	for _, tt := range []struct {
		args []string
		want map[string]any
	}{
		{[]string{"list"}, map[string]any{"operation": "status"}},
		{[]string{"generate"}, map[string]any{"operation": "generate"}},
		{[]string{"import", path}, map[string]any{"operation": "import", "key": base64.StdEncoding.EncodeToString(key)}},
		{[]string{"activate", "key-id"}, map[string]any{"operation": "activate", "id": "key-id"}},
	} {
		t.Run(tt.args[0], func(t *testing.T) {
			called := false
			controlDial = func(socket, action string, payload map[string]any) (control.Response, error) {
				called = true
				if socket != socketPath || action != "memory-keys" || !reflect.DeepEqual(payload, tt.want) {
					t.Error("unexpected memory-key routing or payload")
				}
				return control.Response{OK: true, MemoryKeys: &memorycrypt.Status{}}, nil
			}
			var output bytes.Buffer
			cmd := newMemoryKeyCmd()
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetArgs(tt.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called || !json.Valid(output.Bytes()) {
				t.Fatal("expected control call and JSON status output")
			}
			if strings.Contains(output.String(), base64.StdEncoding.EncodeToString(key)) {
				t.Fatal("key material appeared in output")
			}
		})
	}
}

func TestReadMemoryKeyFile(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "valid")
	key := bytes.Repeat([]byte{7}, 32)
	if err := os.WriteFile(valid, key, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readMemoryKeyFile(valid)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("private raw32 file rejected: %v", err)
	}
	for _, tt := range []struct {
		name string
		size int
		mode os.FileMode
	}{
		{"empty", 0, 0o600}, {"short", 31, 0o600}, {"long", 33, 0o600},
		{"huge", 8192, 0o600}, {"group-readable", 32, 0o640}, {"public", 32, 0o644},
	} {
		path := filepath.Join(dir, tt.name)
		if err := os.WriteFile(path, make([]byte, tt.size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, tt.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := readMemoryKeyFile(path); err == nil {
			t.Errorf("accepted %s", tt.name)
		}
	}
	link := filepath.Join(dir, "symlink")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, dir, filepath.Join(dir, "missing")} {
		if _, err := readMemoryKeyFile(path); err == nil {
			t.Error("accepted symlink, directory, or missing path")
		}
	}
}

func TestMemoryKeyCommandErrors(t *testing.T) {
	previous := controlDial
	t.Cleanup(func() { controlDial = previous })
	for _, tt := range []struct {
		name     string
		response control.Response
		err      error
	}{
		{"transport", control.Response{}, errors.New("unavailable")},
		{"daemon", control.Response{Error: "not configured"}, nil},
		{"missing-status", control.Response{OK: true}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controlDial = func(string, string, map[string]any) (control.Response, error) { return tt.response, tt.err }
			cmd := newMemoryKeyCmd()
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs([]string{"list"})
			if err := cmd.Execute(); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestMemoryKeyCommandRegistered(t *testing.T) {
	previousSocket, previousBuilder, previousUID := socketPath, builderSocket, uid
	t.Cleanup(func() { socketPath, builderSocket, uid = previousSocket, previousBuilder, previousUID })
	cmd, _, err := newRootCmd().Find([]string{"memory-key", "list"})
	if err != nil || cmd.Name() != "list" || cmd.Parent().Name() != "memory-key" {
		t.Fatalf("memory-key list is not registered: %v", err)
	}
}

func TestMemoryKeyCommandRejectsArgumentsBeforeDial(t *testing.T) {
	previous := controlDial
	t.Cleanup(func() { controlDial = previous })
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid arguments reached daemon")
		return control.Response{}, nil
	}
	for _, args := range [][]string{{"list", "secret"}, {"generate", "secret"}, {"import"}, {"activate"}, {"activate", " "}, {"export"}, {"delete"}, {"disable"}} {
		cmd := newMemoryKeyCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Errorf("accepted invalid command %q", args[0])
		}
	}
}
