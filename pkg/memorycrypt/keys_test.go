package memorycrypt

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func testKeyManager(t *testing.T, generate bool) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	m := &Manager{}
	if err := m.Configure(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if generate {
		if _, err := m.Manage("generate", nil); err != nil {
			t.Fatal(err)
		}
	}
	return m, dir
}

func removeTestKey(t *testing.T, dir, id string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, id+".key")); err != nil {
		t.Fatal(err)
	}
}

func TestKeyRotationSurvivesManagerRestart(t *testing.T) {
	m, dir := testKeyManager(t, true)
	first, err := m.Manage("status", nil)
	if err != nil {
		t.Fatal(err)
	}
	plain := bytes.Repeat([]byte("checkpoint before rotation"), 4096)
	oldStream := encryptForTest(t, m, plain, 997)
	next, err := m.Manage("generate", nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Active != first.Active || len(next.Keys) != 2 {
		t.Fatal("generation unexpectedly rotated or lost the original key")
	}
	var newID string
	for _, key := range next.Keys {
		if key.ID != first.Active {
			newID = key.ID
		}
	}
	rotated, err := m.Manage("activate", map[string]any{"id": newID})
	if err != nil || rotated.Active != newID || !rotated.Enabled {
		t.Fatalf("activate: status=%+v err=%v", rotated, err)
	}
	newStream := encryptForTest(t, m, plain, 0)
	if string(oldStream[len(magic):len(magic)+32]) != first.Active || string(newStream[len(magic):len(magic)+32]) != newID {
		t.Fatal("stream headers did not follow key rotation")
	}
	restarted := &Manager{}
	if err := restarted.Configure(dir); err != nil {
		t.Fatal(err)
	}
	status, err := restarted.Manage("status", nil)
	if err != nil || !reflect.DeepEqual(status, rotated) {
		t.Fatalf("restart lost policy: status=%+v err=%v", status, err)
	}
	restartedStream := encryptForTest(t, restarted, plain, 0)
	if string(restartedStream[len(magic):len(magic)+32]) != newID {
		t.Fatal("restarted manager did not write with the rotated active key")
	}
	for _, manager := range []*Manager{m, restarted} {
		for _, stream := range [][]byte{oldStream, newStream, restartedStream} {
			if got, err := decryptForTest(manager, stream, true); err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("rotation lost decryptability: %v", err)
			}
		}
	}
}

func TestKeyManageValidationAndStatusContainsNoSecrets(t *testing.T) {
	u := &Manager{}
	s, err := u.Manage("status", nil)
	if err != nil || s.Configured || s.Enabled || s.Active != "" || len(s.Keys) != 0 {
		t.Fatalf("unconfigured status=%+v err=%v", s, err)
	}
	for _, action := range []string{"generate", "import", "activate", "delete", "export", ""} {
		if _, err := u.Manage(action, nil); err == nil {
			t.Fatalf("unconfigured manager accepted %q", action)
		}
	}
	m, dir := testKeyManager(t, false)
	s, err = m.Manage("status", nil)
	if err != nil || !s.Configured || s.Enabled || m.Enabled() || len(s.Keys) != 0 {
		t.Fatalf("configured/no-key status=%+v err=%v", s, err)
	}
	for _, payload := range []map[string]any{
		nil, {"key": 42}, {"key": "not base64"},
		{"key": strings.Repeat("!", 44)},
		{"key": base64.StdEncoding.EncodeToString(make([]byte, 31))},
		{"key": base64.StdEncoding.EncodeToString(make([]byte, 33))},
	} {
		if _, err := m.Manage("import", payload); err == nil {
			t.Fatal("accepted invalid import")
		}
	}
	key := bytes.Repeat([]byte{0xab}, 32)
	encoded := base64.StdEncoding.EncodeToString(key)
	s, err = m.Manage("import", map[string]any{"key": encoded})
	if err != nil || !s.Enabled || s.Active != keyID(key) || len(s.Keys) != 1 || !m.Enabled() {
		t.Fatalf("import status=%+v err=%v", s, err)
	}
	before := s
	for _, tc := range []struct {
		action  string
		payload map[string]any
	}{
		{"import", map[string]any{"key": encoded}},
		{"activate", nil},
		{"activate", map[string]any{"id": "../../active"}},
		{"activate", map[string]any{"id": strings.ToUpper(s.Active)}},
		{"activate", map[string]any{"id": strings.Repeat("0", 32)}},
		{"delete", map[string]any{"id": s.Active}},
		{"export", map[string]any{"id": s.Active}},
		{"unknown", nil},
	} {
		if _, err := m.Manage(tc.action, tc.payload); err == nil {
			t.Fatalf("accepted invalid management action %q", tc.action)
		}
		after, err := m.Manage("status", nil)
		if err != nil || !reflect.DeepEqual(after, before) {
			t.Fatalf("failed operation changed policy: %v", err)
		}
	}
	stored, err := os.ReadFile(filepath.Join(dir, s.Active+".key"))
	if err != nil || !bytes.Equal(stored, key) {
		t.Fatalf("duplicate/invalid operation changed key: %v", err)
	}
	statusJSON, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{encoded, hex.EncodeToString(key), string(key), dir} {
		if bytes.Contains(statusJSON, []byte(secret)) {
			t.Fatal("status exposed key material or its private directory")
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(statusJSON, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 4 || fields["configured"] == nil || fields["enabled"] == nil || fields["active"] == nil || fields["keys"] == nil {
		t.Fatalf("unexpected status fields: %s", statusJSON)
	}
	var keys []map[string]json.RawMessage
	if err := json.Unmarshal(fields["keys"], &keys); err != nil || len(keys) != 1 || len(keys[0]) != 1 || keys[0]["id"] == nil {
		t.Fatalf("status key entry contains more than an ID: %s", statusJSON)
	}
	for _, name := range []string{"active", s.Active + ".key"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatalf("insecure generated file %s: info=%v err=%v", name, info, err)
		}
	}
}

func TestConfigureRejectsUnsafeDirectories(t *testing.T) {
	if err := (&Manager{}).Configure(""); err == nil {
		t.Fatal("accepted empty directory")
	}
	parent := t.TempDir()
	for _, mode := range []os.FileMode{0755, 0750, 0707} {
		dir := filepath.Join(parent, mode.String())
		if err := os.Mkdir(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := (&Manager{}).Configure(dir); err == nil {
			t.Fatalf("accepted directory permissions %o", mode)
		}
	}
	m, private := testKeyManager(t, false)
	if err := m.Configure(private); err == nil {
		t.Fatal("allowed reconfiguration")
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err := (&Manager{}).Configure(link); err == nil {
		t.Fatal("accepted symlink key directory")
	}
	file := filepath.Join(parent, "regular-file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Manager{}).Configure(file); err == nil {
		t.Fatal("accepted regular file as key directory")
	}
	newDir := filepath.Join(parent, "created")
	if err := (&Manager{}).Configure(newDir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(newDir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("created directory not private: %v", err)
	}
}

func TestConfigureRejectsUnsafeOrInvalidKeyFiles(t *testing.T) {
	for _, target := range []string{"active", "key"} {
		for _, kind := range []string{"public", "symlink", "directory", "oversized", "invalid", "missing"} {
			t.Run(target+"/"+kind, func(t *testing.T) {
				m, dir := testKeyManager(t, true)
				s, err := m.Manage("status", nil)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, "active")
				if target == "key" {
					path = filepath.Join(dir, s.Active+".key")
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "public":
					err = os.WriteFile(path, data, 0600)
					if err == nil {
						err = os.Chmod(path, 0644)
					}
				case "symlink":
					backing := filepath.Join(dir, "backing")
					err = os.WriteFile(backing, data, 0600)
					if err == nil {
						err = os.Symlink(backing, path)
					}
				case "directory":
					err = os.Mkdir(path, 0700)
				case "oversized":
					err = os.WriteFile(path, bytes.Repeat([]byte("a"), 4096), 0600)
				case "invalid":
					data[0] ^= 0xff
					err = os.WriteFile(path, data, 0600)
				case "missing":
					if target == "active" {
						// No active marker is a valid fail-closed configuration.
						restarted := &Manager{}
						if err := restarted.Configure(dir); err != nil || restarted.Enabled() {
							t.Fatalf("missing marker policy: %v", err)
						}
						var dst bytes.Buffer
						if _, err := restarted.Writer(&dst); err == nil || dst.Len() != 0 {
							t.Fatal("missing active marker allowed persistence")
						}
						return
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := (&Manager{}).Configure(dir); err == nil {
					t.Fatal("accepted unsafe or corrupt active key state")
				}
				if target == "key" {
					var dst bytes.Buffer
					if _, err := m.Writer(&dst); err == nil || dst.Len() != 0 {
						t.Fatal("existing manager silently used unsafe/replaced key")
					}
				}
			})
		}
	}
}

func TestKeyFilesRejectHardlinksFIFOsAndNonExactModes(t *testing.T) {
	for _, target := range []string{"active", "key"} {
		for _, kind := range []string{"hardlink", "fifo", "readonly", "special-mode"} {
			t.Run(target+"/"+kind, func(t *testing.T) {
				m, dir := testKeyManager(t, true)
				t.Cleanup(func() { _ = m.Close() })
				s, err := m.Manage("status", nil)
				if err != nil {
					t.Fatal(err)
				}
				stream := encryptForTest(t, m, []byte("protected"), 0)
				path := filepath.Join(dir, "active")
				if target == "key" {
					path = filepath.Join(dir, s.Active+".key")
				}
				switch kind {
				case "hardlink":
					err = os.Link(path, filepath.Join(t.TempDir(), "alias"))
				case "fifo":
					if err = os.Remove(path); err == nil {
						err = unix.Mkfifo(path, 0600)
					}
				case "readonly":
					err = os.Chmod(path, 0400)
				case "special-mode":
					err = os.Chmod(path, 0600|os.ModeSetuid)
				}
				if err != nil {
					t.Fatal(err)
				}
				// A FIFO must be rejected before attempting a blocking read.
				done := make(chan error, 1)
				go func() {
					restarted := &Manager{}
					defer restarted.Close()
					done <- restarted.Configure(dir)
				}()
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("accepted unsafe file")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("opening unsafe file blocked")
				}
				if target == "key" {
					var dst bytes.Buffer
					if _, err := m.Writer(&dst); err == nil || dst.Len() != 0 {
						t.Fatal("writer accepted unsafe key")
					}
					if _, err := m.Reader(bytes.NewReader(stream), true); err == nil {
						t.Fatal("reader accepted unsafe key")
					}
					if _, err := m.Manage("activate", map[string]any{"id": s.Active}); err == nil {
						t.Fatal("activation accepted unsafe key")
					}
				}
			})
		}
	}
}

func TestKeyDirectoryRejectsUnsafeAncestors(t *testing.T) {
	base := t.TempDir()
	private := filepath.Join(base, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err := (&Manager{}).Configure(filepath.Join(link, "keys")); err == nil {
		t.Fatal("accepted symlink ancestor")
	}
	for _, mode := range []os.FileMode{0777, 0770} {
		ancestor := filepath.Join(base, mode.String())
		if err := os.Mkdir(ancestor, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ancestor, mode); err != nil {
			t.Fatal(err)
		}
		if err := (&Manager{}).Configure(filepath.Join(ancestor, "keys")); err == nil {
			t.Fatal("accepted writable nonsticky ancestor")
		}
	}
	sticky := filepath.Join(base, "sticky")
	if err := os.Mkdir(sticky, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sticky, 0777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	m := &Manager{}
	defer m.Close()
	if err := m.Configure(filepath.Join(sticky, "nested", "keys")); err != nil {
		t.Fatalf("trusted sticky ancestor must work: %v", err)
	}
	if err := (&Manager{}).Configure(sticky); err == nil {
		t.Fatal("accepted sticky/nonprivate final directory")
	}
}

func TestKeyDirectoryRemainsPinnedAfterParentReplacement(t *testing.T) {
	for _, replacement := range []string{"directory", "symlink"} {
		t.Run(replacement, func(t *testing.T) {
			base := t.TempDir()
			parent := filepath.Join(base, "parent")
			m := &Manager{}
			defer m.Close()
			if err := m.Configure(filepath.Join(parent, "keys")); err != nil {
				t.Fatal(err)
			}
			first, err := m.Manage("generate", nil)
			if err != nil {
				t.Fatal(err)
			}
			plain := []byte("still pinned")
			before := encryptForTest(t, m, plain, 0)
			moved := filepath.Join(base, "moved")
			if err := os.Rename(parent, moved); err != nil {
				t.Fatal(err)
			}
			decoyParent := parent
			if replacement == "symlink" {
				decoyParent = filepath.Join(base, "decoy")
			}
			decoy := &Manager{}
			defer decoy.Close()
			if err := decoy.Configure(filepath.Join(decoyParent, "keys")); err != nil {
				t.Fatal(err)
			}
			decoyStatus, err := decoy.Manage("generate", nil)
			if err != nil {
				t.Fatal(err)
			}
			if replacement == "symlink" {
				if err := os.Symlink(decoyParent, parent); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				status, err := m.Manage("status", nil)
				if err != nil || !reflect.DeepEqual(status, first) {
					t.Fatalf("status followed replacement or lost directory entries: %+v, %v", status, err)
				}
			}
			after := encryptForTest(t, m, plain, 0)
			for _, stream := range [][]byte{before, after} {
				if got, err := decryptForTest(m, stream, true); err != nil || !bytes.Equal(got, plain) {
					t.Fatalf("key reads followed replacement: %v", err)
				}
			}
			key := bytes.Repeat([]byte{0x59}, 32)
			id := keyID(key)
			imported, err := m.Manage("import", map[string]any{"key": base64.StdEncoding.EncodeToString(key)})
			if err != nil || len(imported.Keys) != 2 {
				t.Fatalf("import into pinned directory: %+v, %v", imported, err)
			}
			if _, err := m.Manage("activate", map[string]any{"id": id}); err != nil {
				t.Fatal(err)
			}
			stored, err := os.ReadFile(filepath.Join(moved, "keys", id+".key"))
			if err != nil || !bytes.Equal(stored, key) {
				t.Fatalf("key write escaped pinned directory: %v", err)
			}
			marker, err := os.ReadFile(filepath.Join(moved, "keys", "active"))
			if err != nil || string(marker) != id+"\n" {
				t.Fatalf("activation escaped pinned directory: %v", err)
			}
			entries, err := os.ReadDir(filepath.Join(moved, "keys"))
			if err != nil || len(entries) != 3 {
				t.Fatalf("activation left temporary files: %v", err)
			}
			unchanged, err := decoy.Manage("status", nil)
			if err != nil || !reflect.DeepEqual(unchanged, decoyStatus) {
				t.Fatalf("replacement directory was modified: %+v, %v", unchanged, err)
			}
			marker, err = os.ReadFile(filepath.Join(decoyParent, "keys", "active"))
			if err != nil || string(marker) != decoyStatus.Active+"\n" {
				t.Fatalf("replacement active marker was modified: %v", err)
			}
		})
	}
}

func TestKeyOwnershipChecks(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires chown privileges to test foreign ownership")
	}
	for _, target := range []string{"directory", "ancestor", "sticky-ancestor", "active", "key"} {
		t.Run(target, func(t *testing.T) {
			m, dir := testKeyManager(t, true)
			t.Cleanup(func() { _ = m.Close() })
			s, err := m.Manage("status", nil)
			if err != nil {
				t.Fatal(err)
			}
			path, configurePath := dir, dir
			switch target {
			case "ancestor", "sticky-ancestor":
				configurePath = filepath.Join(dir, "keys")
				if target == "sticky-ancestor" {
					if err := os.Chmod(dir, 0777|os.ModeSticky); err != nil {
						t.Fatal(err)
					}
				}
			case "active":
				path = filepath.Join(dir, "active")
			case "key":
				path = filepath.Join(dir, s.Active+".key")
			}
			if err := os.Chown(path, 1, -1); err != nil {
				t.Skipf("cannot change owner: %v", err)
			}
			t.Cleanup(func() { _ = os.Chown(path, os.Geteuid(), -1) })
			restarted := &Manager{}
			defer restarted.Close()
			if err := restarted.Configure(configurePath); err == nil {
				t.Fatal("accepted foreign ownership")
			}
			if target == "key" {
				var dst bytes.Buffer
				if _, err := m.Writer(&dst); err == nil || dst.Len() != 0 {
					t.Fatal("writer accepted foreign-owned key")
				}
			}
		})
	}
}

func TestKeyManagerCloseDoesNotDisablePolicy(t *testing.T) {
	for _, generate := range []bool{false, true} {
		m, dir := testKeyManager(t, generate)
		var stream []byte
		if generate {
			stream = encryptForTest(t, m, []byte("encrypted"), 0)
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		if m.Enabled() != generate {
			t.Fatal("close changed encryption policy")
		}
		if err := m.Configure(dir); err == nil {
			t.Fatal("close permitted reconfiguration")
		}
		var dst bytes.Buffer
		if _, err := m.Writer(&dst); err == nil || dst.Len() != 0 {
			t.Fatal("closed manager allowed plaintext fallback")
		}
		if _, err := m.Manage("generate", nil); err == nil {
			t.Fatal("closed manager allowed key generation")
		}
		s, err := m.Manage("status", nil)
		if err == nil || !s.Configured {
			t.Fatalf("closed manager lost configured sentinel: %+v, %v", s, err)
		}
		if generate {
			if _, err := m.Reader(bytes.NewReader(stream), true); err == nil {
				t.Fatal("closed manager loaded a key")
			}
		}
	}
}
