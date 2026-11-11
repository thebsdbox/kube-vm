//go:build linux && amd64

package vmm

import (
	"bytes"
	"compress/gzip"
	"encoding/gob"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"kube-vm/pkg/memorycrypt"
	"kube-vm/virtio/mmio"

	"golang.org/x/sys/unix"
)

// These tests must not run in parallel: the persistence policy is daemon-wide.
func encryptionTestPolicy(t *testing.T, generate bool) *memorycrypt.Manager {
	t.Helper()
	previous := memorycrypt.Default
	memorycrypt.Default = &memorycrypt.Manager{}
	t.Cleanup(func() { memorycrypt.Default = previous })
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := memorycrypt.Default.Configure(dir); err != nil {
		t.Fatal(err)
	}
	manager := memorycrypt.Default
	t.Cleanup(func() { _ = manager.Close() })
	if generate {
		if _, err := memorycrypt.Default.Manage("generate", nil); err != nil {
			t.Fatal(err)
		}
	}
	return memorycrypt.Default
}

func encryptedRAMBytes(t *testing.T, m *VM) []byte {
	t.Helper()
	if m.ramFile == nil {
		t.Fatal("RAM was not spilled")
	}
	info, err := m.ramFile.Stat()
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(io.NewSectionReader(m.ramFile, 0, info.Size()))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 || !bytes.HasPrefix(data, []byte("KVMENC01")) || len(data) <= len(m.mem) {
		t.Fatalf("spill is not private encrypted RAM: mode=%v size=%d", info.Mode(), len(data))
	}
	if _, err := os.Stat(m.ramFile.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("spill has a visible pathname: %v", err)
	}
	return data
}

func TestEncryptedRAMSpillRestoresExactBytes(t *testing.T) {
	encryptionTestPolicy(t, true)
	t.Setenv("TMPDIR", t.TempDir())
	m := ramTestVM(t)
	for cycle := 0; cycle < 3; cycle++ {
		ramPattern(m.mem, cycle)
		want := bytes.Clone(m.mem)
		address := &m.mem[0]
		if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
			t.Fatal(err)
		}
		file := m.ramFile
		ciphertext := encryptedRAMBytes(t, m)
		if bytes.Contains(ciphertext, want[:128]) || bytes.Contains(ciphertext, want[len(want)/2:len(want)/2+128]) {
			t.Fatal("spill exposes plaintext RAM")
		}
		assertRAMNonresident(t, m.mem)
		got, err := m.snapshotRAM()
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("snapshot spilled encrypted RAM: %v", err)
		}
		assertRAMNonresident(t, m.mem)
		if err := m.Resume(); err != nil {
			t.Fatal(err)
		}
		if m.IsPaused() || m.ramFile != nil || m.ramRelease != nil || &m.mem[0] != address || !bytes.Equal(m.mem, want) {
			t.Fatal("encrypted restore changed mapping, RAM, or lifecycle state")
		}
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("restore leaked spill descriptor: %v", err)
		}
	}
}

func TestEncryptedRAMTamperRetainsPauseFileAndGate(t *testing.T) {
	encryptionTestPolicy(t, true)
	m := ramTestVM(t)
	var err error
	m.mmio, err = mmio.NewBus(nil, mmio.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ramPattern(m.mem, 7)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	file := m.ramFile
	valid := encryptedRAMBytes(t, m)
	// Corrupt the authenticated end marker. A full RAM-sized read succeeds;
	// only draining/authenticating EOF prevents an unsafe resume here.
	if _, err := file.WriteAt([]byte{valid[len(valid)-1] ^ 1}, int64(len(valid)-1)); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err == nil {
		t.Fatal("resumed RAM with a corrupt authentication trailer")
	}
	if !m.IsPaused() || m.ramFile != file || m.ramRelease == nil {
		t.Fatal("authentication failure released pause, backup, or I/O gate")
	}
	if _, err := m.snapshotRAM(); err == nil {
		t.Fatal("snapshot accepted corrupt encrypted RAM")
	}
	if err := m.Pause(); err != nil || m.ramFile != file {
		t.Fatalf("repeated pause replaced corrupt backup: %v", err)
	}
	entered := make(chan struct{})
	go func() {
		release := m.mmio.Quiesce()
		release()
		close(entered)
	}()
	select {
	case <-entered:
		t.Fatal("failed restore released device gate")
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := file.WriteAt(valid, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("successful authenticated retry did not release gate")
	}
	if m.IsPaused() || m.ramFile != nil || m.ramRelease != nil || !bytes.Equal(m.mem, want) {
		t.Fatal("authenticated retry did not restore exact RAM and running state")
	}
}

func TestEncryptedRAMConfiguredWithoutKeyFailsClosed(t *testing.T) {
	encryptionTestPolicy(t, false)
	for _, sensitive := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "sensitive"}[sensitive], func(t *testing.T) {
			m := ramTestVM(t)
			var err error
			m.mmio, err = mmio.NewBus(nil, mmio.Config{})
			if err != nil {
				t.Fatal(err)
			}
			// No locking is needed: the failure must precede any RAM changes.
			m.memoryOnly = sensitive
			ramPattern(m.mem, 11)
			want := bytes.Clone(m.mem)
			if err := m.Pause(PauseOptions{ToDisk: true}); err == nil {
				t.Fatal("configured/no-key policy persisted RAM")
			}
			if !m.IsPaused() || m.ramFile != nil || m.ramRelease != nil || !bytes.Equal(m.mem, want) {
				t.Fatal("failed encryption changed RAM or retained a spill/gate")
			}
			if sensitive {
				if _, err := m.snapshotRAM(); err == nil {
					t.Fatal("sensitive snapshot bypassed missing encryption key")
				}
			}
			if err := m.Resume(); err != nil || !bytes.Equal(m.mem, want) {
				t.Fatalf("resident RAM could not resume after failed spill: %v", err)
			}
		})
	}
}

func TestEncryptedCheckpointWithoutKeyFailsBeforeCapture(t *testing.T) {
	encryptionTestPolicy(t, false)
	m := ramTestVM(t)
	ramPattern(m.mem, 17)
	want := bytes.Clone(m.mem)
	dir := t.TempDir()
	path := filepath.Join(dir, "existing.snap")
	original := []byte("previous checkpoint must survive failed overwrite")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveState(path); err == nil {
		t.Fatal("saved checkpoint without the required encryption key")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("failed save changed the existing checkpoint: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("failed save left temporary checkpoint/disk assets: %v", err)
	}
	if m.IsPaused() || !bytes.Equal(m.mem, want) {
		t.Fatal("missing-key preflight paused or changed guest RAM")
	}
}

func TestEncryptedSensitiveRAMSpillErasesAndRestores(t *testing.T) {
	encryptionTestPolicy(t, true)
	m := ramTestVM(t)
	// Use one page, not the normal minimum VM size, to accommodate low memlock
	// limits. This is a RAM lifecycle test, not VM construction or KVM setup.
	if err := unix.Munmap(m.mem); err != nil {
		t.Fatal(err)
	}
	m.mem = nil
	var err error
	m.mem, err = unix.Mmap(-1, 0, os.Getpagesize(), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Mlock(m.mem); err != nil {
		t.Skipf("sensitive RAM requires one page of memlock allowance: %v", err)
	}
	t.Cleanup(func() { _ = unix.Munlock(m.mem) })
	// resumeRAM intentionally disables daemon core dumps. Restore this process
	// setting after the test so unrelated tests retain their original policy.
	dumpable, _, errno := unix.Syscall6(unix.SYS_PRCTL, unix.PR_GET_DUMPABLE, 0, 0, 0, 0, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	t.Cleanup(func() {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, dumpable, 0, 0, 0); err != nil {
			t.Error(err)
		}
	})
	m.memoryOnly = true
	ramPattern(m.mem, 23)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	assertRAMNonresident(t, m.mem)
	if !bytes.Equal(m.mem, make([]byte, len(m.mem))) {
		t.Fatal("sensitive spill left plaintext in the unlocked mapping")
	}
	ciphertext := encryptedRAMBytes(t, m)
	if bytes.Contains(ciphertext, want[:128]) {
		t.Fatal("sensitive spill contains plaintext")
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	if !m.memoryOnly || m.IsPaused() || m.ramFile != nil || !bytes.Equal(m.mem, want) {
		t.Fatal("sensitive restore lost plaintext, protection marker, or running state")
	}
	if !m.ramLocked {
		t.Fatal("sensitive restore did not retain the mapping lock")
	}
	if err := m.ProtectMemory(); err != nil || !m.ramLocked {
		t.Fatalf("repeated protection lost the mapping lock: %v", err)
	}
	// Protection must survive another spill/restore cycle.
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.mem, make([]byte, len(m.mem))) {
		t.Fatal("second sensitive spill did not erase RAM")
	}
	if m.ramLocked {
		t.Fatal("erased discarded mapping is still marked locked")
	}
	valid := encryptedRAMBytes(t, m)
	if _, err := m.ramFile.WriteAt([]byte{valid[len(valid)-1] ^ 1}, int64(len(valid)-1)); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err == nil || !m.ramLocked || !m.IsPaused() {
		t.Fatal("failed sensitive restore lost the lock or resumed unauthenticated RAM")
	}
	if _, err := m.ramFile.WriteAt(valid, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err != nil || !bytes.Equal(m.mem, want) {
		t.Fatalf("second sensitive restore: %v", err)
	}
}

func TestEncryptedSnapshotReadWithoutKVM(t *testing.T) {
	manager := encryptionTestPolicy(t, true)
	for _, protected := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "protected"}[protected], func(t *testing.T) {
			state := VMSnapshot{
				Magic: snapshotMagic, Version: SnapshotVersion,
				ProtectedMemory: protected,
				Config:          SnapshotConfig{UID: "encrypted-test", MemSize: 4096, NumCPU: 1},
				Mem:             bytes.Repeat([]byte("snapshot-secret!"), 256),
			}
			var data bytes.Buffer
			writer, err := manager.Writer(&data)
			if err != nil {
				t.Fatal(err)
			}
			gz := gzip.NewWriter(writer)
			if err := gob.NewEncoder(gz).Encode(&state); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			valid := bytes.Clone(data.Bytes())
			if bytes.Contains(valid, state.Mem[:64]) {
				t.Fatal("encrypted snapshot contains guest plaintext")
			}
			path := filepath.Join(t.TempDir(), "encrypted.snap")
			check := func(data []byte, success bool) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				got, err := ReadSnapshot(path)
				if success {
					if err != nil || !reflect.DeepEqual(got, &state) {
						t.Fatalf("encrypted snapshot roundtrip mismatch: %v", err)
					}
				} else if err == nil || got != nil {
					t.Fatal("ReadSnapshot accepted unauthenticated or incomplete metadata")
				}
			}
			check(valid, true)
			corrupt := bytes.Clone(valid)
			corrupt[len(corrupt)-1] ^= 1
			check(corrupt, false)
			for _, cut := range []int{1, 8, 71, len(valid) / 2, len(valid) - 20, len(valid) - 1} {
				check(valid[:cut], false)
			}
			check(append(bytes.Clone(valid), 0x00), false)
		})
	}
}

func TestEncryptedPolicyStillReadsLegacySnapshots(t *testing.T) {
	encryptionTestPolicy(t, true)
	// Compatibility is intentional for ordinary, non-sensitive legacy state.
	state := VMSnapshot{Magic: snapshotMagic, Mem: []byte{1, 2, 3}, CPU: []VMSnapshotCPU{{}}}
	for _, compressed := range []bool{false, true} {
		var data bytes.Buffer
		var writer io.Writer = &data
		var gz *gzip.Writer
		if compressed {
			gz = gzip.NewWriter(&data)
			writer = gz
		}
		if err := gob.NewEncoder(writer).Encode(&state); err != nil {
			t.Fatal(err)
		}
		if gz != nil {
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(t.TempDir(), "legacy.snap")
		if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		if got.Version != 1 || got.ProtectedMemory || got.Config.MemSize != len(state.Mem) || got.Config.NumCPU != len(state.CPU) || !bytes.Equal(got.Mem, state.Mem) {
			t.Fatal("encrypted policy changed ordinary legacy snapshot compatibility")
		}
	}
}

func TestPlaintextRAMSpillResumesAndNextPauseEncrypts(t *testing.T) {
	for _, generate := range []bool{false, true} {
		t.Run(map[bool]string{false: "configured-no-key", true: "active-key"}[generate], func(t *testing.T) {
			manager := encryptionTestPolicy(t, generate)
			m := ramTestVM(t)
			ramPattern(m.mem, 31)
			want := bytes.Clone(m.mem)
			address := &m.mem[0]
			plaintext := PauseOptions{ToDisk: true, NoEncryption: true}
			if err := m.Pause(plaintext); err != nil {
				t.Fatal(err)
			}
			file := m.ramFile
			if file == nil || m.ramEncrypted || !m.IsPaused() {
				t.Fatal("explicit plaintext pause did not retain the spill mode")
			}
			info, err := file.Stat()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(io.NewSectionReader(file, 0, info.Size()))
			if err != nil || info.Mode().Perm() != 0600 || !bytes.Equal(data, want) {
				t.Fatalf("spill is not private exact plaintext RAM: %v", err)
			}
			if _, err := os.Stat(file.Name()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("plaintext spill has visible pathname: %v", err)
			}
			assertRAMNonresident(t, m.mem)
			if got, err := m.snapshotRAM(); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("snapshot plaintext spill under configured policy: %v", err)
			}
			assertRAMNonresident(t, m.mem)
			if err := m.Pause(plaintext); err != nil || m.ramFile != file {
				t.Fatalf("same-mode pause replaced spill: %v", err)
			}
			if err := m.Pause(PauseOptions{ToDisk: true}); err == nil || !strings.Contains(err.Error(), "resume") {
				t.Fatalf("changed spill mode without resume: %v", err)
			}
			if m.ramFile != file || m.ramEncrypted || !m.IsPaused() {
				t.Fatal("mode-change rejection changed existing spill")
			}
			// No resume option: the per-spill bit, not current default policy,
			// must allow this plaintext backup to restore automatically.
			if err := m.Resume(); err != nil {
				t.Fatal(err)
			}
			if m.IsPaused() || m.ramFile != nil || m.ramEncrypted || m.ramRelease != nil || &m.mem[0] != address || !bytes.Equal(m.mem, want) {
				t.Fatal("plaintext resume changed RAM, mapping, or lifecycle")
			}
			if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("plaintext resume leaked spill descriptor: %v", err)
			}
			if !generate {
				if err := m.Pause(PauseOptions{ToDisk: true}); err == nil {
					t.Fatal("plaintext choice persisted into subsequent default pause")
				}
				if m.ramFile != nil || !bytes.Equal(m.mem, want) {
					t.Fatal("missing-key default pause changed resident RAM")
				}
				if err := m.Resume(); err != nil {
					t.Fatal(err)
				}
				if _, err := manager.Manage("generate", nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
				t.Fatal(err)
			}
			encryptedFile := m.ramFile
			encryptedRAMBytes(t, m)
			if !m.ramEncrypted {
				t.Fatal("subsequent default pause did not record encrypted format")
			}
			if err := m.Pause(plaintext); err == nil || !strings.Contains(err.Error(), "resume") {
				t.Fatalf("changed encrypted spill to plaintext without resume: %v", err)
			}
			if m.ramFile != encryptedFile || !m.ramEncrypted || !m.IsPaused() {
				t.Fatal("mode-change rejection lost encrypted backup")
			}
			if err := m.Resume(); err != nil || !bytes.Equal(m.mem, want) {
				t.Fatalf("default encrypted resume: %v", err)
			}
		})
	}
}

func TestPlaintextPauseRequiresDiskBeforeChangingVM(t *testing.T) {
	encryptionTestPolicy(t, true)
	m := ramTestVM(t)
	ramPattern(m.mem, 37)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{NoEncryption: true, WakeOnNetwork: true}); err == nil || !strings.Contains(err.Error(), "disk-backed") {
		t.Fatalf("accepted plaintext flag without disk spill: %v", err)
	}
	if m.IsPaused() || m.wakeEnabled || m.wakeArmed.Load() || m.ramFile != nil || !bytes.Equal(m.mem, want) {
		t.Fatal("invalid plaintext option changed VM state")
	}
}

func TestEncryptedSpillModeRejectsPlaintextReplacement(t *testing.T) {
	encryptionTestPolicy(t, true)
	m := ramTestVM(t)
	var err error
	m.mmio, err = mmio.NewBus(nil, mmio.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ramPattern(m.mem, 39)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	file := m.ramFile
	valid := encryptedRAMBytes(t, m)
	if err := file.Truncate(int64(len(want))); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(want, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err == nil || !strings.Contains(err.Error(), "encrypted memory file required") {
		t.Fatalf("encrypted spill silently downgraded to plaintext: %v", err)
	}
	if !m.IsPaused() || m.ramFile != file || !m.ramEncrypted || m.ramRelease == nil {
		t.Fatal("rejected downgrade lost spill, encryption mode, pause, or gate")
	}
	if _, err := m.snapshotRAM(); err == nil {
		t.Fatal("snapshot accepted a plaintext replacement of an encrypted spill")
	}
	if err := file.Truncate(int64(len(valid))); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(valid, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err != nil || !bytes.Equal(m.mem, want) {
		t.Fatalf("authenticated retry after downgrade attempt: %v", err)
	}
	if m.ramEncrypted || m.ramFile != nil || m.ramRelease != nil || m.IsPaused() {
		t.Fatal("successful retry retained spill state or device gate")
	}
}

func TestProtectedRAMRejectsPlaintextPersistenceBeforeSideEffects(t *testing.T) {
	for _, generate := range []bool{false, true} {
		t.Run(map[bool]string{false: "configured-no-key", true: "active-key"}[generate], func(t *testing.T) {
			encryptionTestPolicy(t, generate)
			m := ramTestVM(t)
			m.memoryOnly = true // Rejection precedes locking or discarding RAM.
			ramPattern(m.mem, 41)
			want := bytes.Clone(m.mem)
			// A nonexistent temp directory makes an attempted spill observable
			// as an unrelated filesystem error instead of the policy error.
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
			if err := m.Pause(PauseOptions{ToDisk: true, NoEncryption: true}); err == nil || !strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("protected plaintext pause did not reject before file creation: %v", err)
			}
			if !m.IsPaused() || m.ramFile != nil || m.ramRelease != nil || !bytes.Equal(m.mem, want) {
				t.Fatal("rejected protected spill lost resident RAM or retained a gate")
			}
			if err := m.Resume(); err != nil {
				t.Fatal(err)
			}
			if !m.IsMemoryProtected() {
				t.Fatal("protected VM did not expose its irreversible guard")
			}
			if err := m.RestoreState("missing.snap", SnapshotOptions{NoEncryption: true}); err == nil || !strings.Contains(err.Error(), "protected memory") {
				t.Fatalf("protected plaintext restore did not reject before reading a file: %v", err)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "existing.snap")
			original := []byte("previous checkpoint")
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			for _, destination := range []string{path, filepath.Join(dir, "missing", "new.snap")} {
				if err := m.SaveState(destination, SnapshotOptions{NoEncryption: true}); err == nil || !strings.Contains(err.Error(), "protected memory") {
					t.Fatalf("protected save did not reject before creating temp: %v", err)
				}
			}
			if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, original) {
				t.Fatalf("rejected plaintext re-save changed checkpoint: %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Fatalf("rejected save left temp/storage assets: %v", err)
			}
			if m.IsPaused() || !m.memoryOnly || !bytes.Equal(m.mem, want) {
				t.Fatal("rejected protected save changed VM state")
			}
		})
	}
}

func snapshotOptionsFixture(t *testing.T, manager *memorycrypt.Manager, state *VMSnapshot, compressed, encrypted bool) []byte {
	t.Helper()
	var data bytes.Buffer
	w, err := manager.WriterWithOptions(&data, !encrypted)
	if err != nil {
		t.Fatal(err)
	}
	var out io.Writer = w
	var gz *gzip.Writer
	if compressed {
		gz = gzip.NewWriter(w)
		out = gz
	}
	if err := gob.NewEncoder(out).Encode(state); err != nil {
		t.Fatal(err)
	}
	if gz != nil {
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(data.Bytes())
}

func TestSnapshotRestoreOptionsAndInspectionWithoutKVM(t *testing.T) {
	manager := encryptionTestPolicy(t, true)
	for _, protected := range []bool{false, true} {
		for _, compressed := range []bool{false, true} {
			for _, encrypted := range []bool{false, true} {
				name := map[bool]string{false: "ordinary", true: "protected"}[protected] +
					map[bool]string{false: "/gob", true: "/gzip"}[compressed] +
					map[bool]string{false: "/plaintext", true: "/encrypted"}[encrypted]
				t.Run(name, func(t *testing.T) {
					state := &VMSnapshot{
						Magic: snapshotMagic, Version: SnapshotVersion, ProtectedMemory: protected,
						Config: SnapshotConfig{UID: "options-test", MemSize: 4096, NumCPU: 1},
						Mem:    bytes.Repeat([]byte{0x19}, 4096), CPU: []VMSnapshotCPU{{}},
					}
					data := snapshotOptionsFixture(t, manager, state, compressed, encrypted)
					path := filepath.Join(t.TempDir(), "options.snap")
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
					if got, err := ReadSnapshot(path); err != nil || !reflect.DeepEqual(got, state) {
						t.Fatalf("format-independent inspection: %v", err)
					}
					for _, optOut := range []bool{false, true} {
						got, err := ReadSnapshotWithOptions(path, SnapshotOptions{NoEncryption: optOut})
						wantOK := encrypted && !optOut || !encrypted && optOut && !protected
						if wantOK {
							if err != nil || !reflect.DeepEqual(got, state) {
								t.Fatalf("noEncryption=%v restore mismatch: %v", optOut, err)
							}
						} else if err == nil || got != nil {
							t.Fatalf("noEncryption=%v accepted forbidden format/protection", optOut)
						}
					}
					if encrypted {
						// Decoding gob is not sufficient: authenticate the final
						// record even after the complete metadata was decoded.
						data[len(data)-1] ^= 1
						if err := os.WriteFile(path, data, 0600); err != nil {
							t.Fatal(err)
						}
						if got, err := ReadSnapshot(path); err == nil || got != nil {
							t.Fatal("inspection accepted tampered encryption trailer")
						}
						for _, optOut := range []bool{false, true} {
							if got, err := ReadSnapshotWithOptions(path, SnapshotOptions{NoEncryption: optOut}); err == nil || got != nil {
								t.Fatalf("noEncryption=%v bypassed authentication", optOut)
							}
						}
					}
				})
			}
		}
	}
}

func TestSnapshotPlaintextRestoreWithUnconfiguredAndNoKeyPolicy(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy-unconfigured", true: "configured-no-key"}[configured], func(t *testing.T) {
			var manager *memorycrypt.Manager
			if configured {
				manager = encryptionTestPolicy(t, false)
			} else {
				previous := memorycrypt.Default
				manager = &memorycrypt.Manager{}
				memorycrypt.Default = manager
				t.Cleanup(func() { memorycrypt.Default = previous })
			}
			state := &VMSnapshot{Magic: snapshotMagic, Version: SnapshotVersion,
				Config: SnapshotConfig{MemSize: 3, NumCPU: 1}, Mem: []byte{1, 2, 3}, CPU: []VMSnapshotCPU{{}}}
			for _, compressed := range []bool{false, true} {
				path := filepath.Join(t.TempDir(), "plaintext.snap")
				if err := os.WriteFile(path, snapshotOptionsFixture(t, manager, state, compressed, false), 0600); err != nil {
					t.Fatal(err)
				}
				for _, optOut := range []bool{true, false} {
					got, err := ReadSnapshotWithOptions(path, SnapshotOptions{NoEncryption: optOut})
					if optOut || !configured {
						if err != nil || !reflect.DeepEqual(got, state) {
							t.Fatalf("noEncryption=%v plaintext restore: %v", optOut, err)
						}
					} else if err == nil || got != nil {
						t.Fatal("previous opt-out weakened default configured restore")
					}
				}
			}
		})
	}
}

func TestRestoreStateWrongFormatPreservesRAMWithoutKVM(t *testing.T) {
	manager := encryptionTestPolicy(t, true)
	m := ramTestVM(t)
	ramPattern(m.mem, 47)
	want := bytes.Clone(m.mem)
	state := &VMSnapshot{Magic: snapshotMagic, Version: SnapshotVersion, Mem: []byte("fixture RAM")}
	for _, encrypted := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "wrong-format.snap")
		data := snapshotOptionsFixture(t, manager, state, true, encrypted)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		var err error
		if encrypted {
			err = m.RestoreState(path, SnapshotOptions{NoEncryption: true})
		} else {
			err = m.RestoreState(path)
		}
		if err == nil || !strings.Contains(err.Error(), "decrypt snapshot") {
			t.Fatalf("RestoreState did not reject wrong format before hardware restore: %v", err)
		}
		if m.IsPaused() || m.ramFile != nil || !bytes.Equal(m.mem, want) {
			t.Fatal("wrong-format restore changed existing VM RAM/lifecycle")
		}
	}
}

func TestLegacyPolicyStillRejectsPlaintextProtectedMemory(t *testing.T) {
	previous := memorycrypt.Default
	manager := &memorycrypt.Manager{}
	memorycrypt.Default = manager
	t.Cleanup(func() { memorycrypt.Default = previous })
	state := &VMSnapshot{Magic: snapshotMagic, Version: SnapshotVersion, ProtectedMemory: true,
		Mem: []byte("secret memory"), Config: SnapshotConfig{NumCPU: 1}}
	path := filepath.Join(t.TempDir(), "protected-plaintext.snap")
	if err := os.WriteFile(path, snapshotOptionsFixture(t, manager, state, true, false), 0600); err != nil {
		t.Fatal(err)
	}
	for _, noEncryption := range []bool{false, true} {
		if _, err := ReadSnapshotWithOptions(path, SnapshotOptions{NoEncryption: noEncryption}); err == nil {
			t.Fatalf("unconfigured policy accepted protected plaintext, no_encryption=%v", noEncryption)
		}
	}
	m := ramTestVM(t)
	m.memoryOnly = true
	if err := m.RestoreState("missing.snap"); err == nil || !strings.Contains(err.Error(), "protected memory") {
		t.Fatalf("protected destination accepted legacy plaintext policy: %v", err)
	}
}
