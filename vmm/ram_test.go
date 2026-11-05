//go:build linux && amd64

package vmm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"kube-vm/virtio"
	"kube-vm/virtio/mmio"
	"kube-vm/virtio/virtq"

	"golang.org/x/sys/unix"
)

func ramTestVM(t *testing.T) *VM {
	t.Helper()
	mem, err := unix.Mmap(-1, 0, MemSizeMin, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		t.Fatal(err)
	}
	m := &VM{mem: mem, doneC: make(chan struct{}), wakeC: make(chan struct{}, 1)}
	m.pauseCond = sync.NewCond(&m.pauseMu)
	t.Cleanup(func() {
		if !isShutdown(m.doneC) {
			if err := m.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	return m
}

func ramPattern(mem []byte, cycle int) {
	for i := range mem {
		mem[i] = byte(i*17 + i/251 + cycle)
	}
}

func assertRAMNonresident(t *testing.T, mem []byte) {
	t.Helper()
	resident := make([]byte, (len(mem)+os.Getpagesize()-1)/os.Getpagesize())
	_, _, errno := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&mem[0])), uintptr(len(mem)), uintptr(unsafe.Pointer(&resident[0])))
	if errno != 0 {
		t.Fatal(errno)
	}
	for i, v := range resident {
		if v&1 != 0 {
			t.Fatalf("RAM page %d is still resident", i)
		}
	}
}

func TestPausedRAMCyclesReleasePagesAndRestoreExactBytes(t *testing.T) {
	// Leave CWD unchanged while selecting an unrelated operator-owned directory.
	t.Setenv("TMPDIR", t.TempDir())
	m := ramTestVM(t)
	address := &m.mem[0]
	for cycle := 0; cycle < 4; cycle++ {
		ramPattern(m.mem, cycle)
		want := bytes.Clone(m.mem)
		if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
			t.Fatal(err)
		}
		f := m.ramFile
		if f == nil {
			t.Fatal("Pause did not spill RAM")
		}
		if filepath.Clean(filepath.Dir(f.Name())) != filepath.Clean(os.TempDir()) {
			t.Fatalf("spill directory %q does not honor TMPDIR %q", filepath.Dir(f.Name()), os.TempDir())
		}
		stat, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if stat.Mode().Perm() != 0600 || stat.Size() != int64(len(m.mem)) {
			t.Fatalf("RAM file mode=%v size=%d", stat.Mode(), stat.Size())
		}
		if _, err := os.Stat(f.Name()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("RAM file was not unlinked: %v", err)
		}
		assertRAMNonresident(t, m.mem)
		if err := m.Pause(); err != nil {
			t.Fatal(err)
		}
		if m.ramFile != f {
			t.Fatal("repeated Pause replaced the backup with discarded pages")
		}
		got, err := m.snapshotRAM()
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("snapshot of spilled RAM: %v", err)
		}
		assertRAMNonresident(t, m.mem)
		if err := m.Resume(); err != nil {
			t.Fatal(err)
		}
		if m.paused || m.ramFile != nil || m.ramRelease != nil || &m.mem[0] != address || !bytes.Equal(m.mem, want) {
			t.Fatal("Resume changed mapping address, state, or RAM contents")
		}
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("Resume leaked RAM descriptor: %v", err)
		}
		if err := m.Resume(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPauseDefaultsRetainResidentRAMAndDoNotWake(t *testing.T) {
	m := ramTestVM(t)
	ramPattern(m.mem, 2)
	want := bytes.Clone(m.mem)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	startRAMWake(m)
	for _, opts := range [][]PauseOptions{nil, {{}}} {
		if err := m.Pause(opts...); err != nil {
			t.Fatal(err)
		}
		m.networkActivity()()
		time.Sleep(20 * time.Millisecond)
		func() {
			m.snapshotMu.Lock()
			defer m.snapshotMu.Unlock()
			if !m.paused || m.ramFile != nil || m.ramRelease != nil || m.wakeEnabled || m.wakeArmed.Load() || m.wakeRequested.Load() {
				t.Fatal("default pause spilled RAM or enabled network wake")
			}
			resident := make([]byte, len(m.mem)/os.Getpagesize())
			_, _, errno := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&m.mem[0])), uintptr(len(m.mem)), uintptr(unsafe.Pointer(&resident[0])))
			if errno != 0 {
				t.Fatal(errno)
			}
			for i, page := range resident {
				if page&1 == 0 {
					t.Fatalf("default pause reclaimed RAM page %d", i)
				}
			}
			if !bytes.Equal(want, m.mem) {
				t.Fatal("default pause changed RAM")
			}
		}()
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
}

func TestSpillPausedRAMUpgradeAndNetworkWake(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	m := ramTestVM(t)
	ramPattern(m.mem, 9)
	want := bytes.Clone(m.mem)
	startRAMWake(m)
	if err := m.Pause(PauseOptions{WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	if m.ramFile != nil {
		t.Fatal("first pause spilled RAM")
	}
	if paused, err := m.SpillPausedRAM(); err != nil || !paused {
		t.Fatalf("disk upgrade=%v err=%v", paused, err)
	}
	if m.ramFile == nil || !m.wakeEnabled {
		t.Fatal("upgrade did not spill RAM or retain network wake")
	}
	assertRAMNonresident(t, m.mem)
	m.networkActivity()()
	deadline := time.Now().Add(time.Second)
	for m.IsPaused() {
		if time.Now().After(deadline) {
			t.Fatal("disk-backed VM did not wake on network")
		}
		time.Sleep(time.Millisecond)
	}
	m.snapshotMu.Lock()
	if m.ramFile != nil || !bytes.Equal(want, m.mem) {
		t.Error("network wake did not restore exact RAM")
	}
	m.snapshotMu.Unlock()
	if paused, err := m.SpillPausedRAM(); err != nil || paused || m.IsPaused() {
		t.Fatalf("stale disk timer re-paused a resumed VM: paused=%v err=%v", paused, err)
	}
}

func TestPauseWakeWithoutDiskAndRepeatedOptions(t *testing.T) {
	m := ramTestVM(t)
	ramPattern(m.mem, 4)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(); err != nil {
		t.Fatal(err)
	}
	if !m.paused || m.ramFile != nil || !m.wakeEnabled || !m.wakeArmed.Load() {
		t.Fatal("wake-only pause spilled RAM or repeated pause disabled wake")
	}
	// An explicit disk request can upgrade an existing in-memory pause.
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	f := m.ramFile
	if err := m.Pause(); err != nil || m.ramFile != f || f == nil || !m.wakeEnabled {
		t.Fatalf("repeated default pause changed disk/wake state: %v", err)
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(PauseOptions{WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	m.networkActivity()()
	startRAMWake(m)
	deadline := time.Now().Add(time.Second)
	for {
		m.snapshotMu.Lock()
		resumed := !m.paused
		m.snapshotMu.Unlock()
		if resumed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("wake-only pause did not resume")
		}
		time.Sleep(time.Millisecond)
	}
	if !bytes.Equal(want, m.mem) {
		t.Fatal("wake-only pause changed RAM")
	}
}

type failingRAMWriter struct {
	writeErr, syncErr error
}

func TestPausedRAMCreateFailurePreservesMemoryAndReleasesGate(t *testing.T) {
	m := ramTestVM(t)
	m.mmio, _ = mmio.NewBus(nil, mmio.Config{})
	ramPattern(m.mem, 6)
	want := bytes.Clone(m.mem)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-spill-directory"))
	if err := m.Pause(PauseOptions{ToDisk: true}); err == nil {
		t.Fatal("Pause accepted an unavailable spill directory")
	}

	if !m.paused || m.ramFile != nil || m.ramRelease != nil || !bytes.Equal(want, m.mem) {
		t.Fatal("failed Pause discarded RAM or retained the device gate")
	}
	release := m.mmio.Quiesce()
	release()
	if err := m.Resume(); err != nil || !bytes.Equal(want, m.mem) {
		t.Fatalf("Resume after failed Pause: %v", err)
	}
}

func (f failingRAMWriter) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return len(p) / 2, f.writeErr
	}
	return len(p), nil
}
func (f failingRAMWriter) Sync() error { return f.syncErr }

func TestPausedRAMWriteFailuresPreserveMemory(t *testing.T) {
	m := ramTestVM(t)
	ramPattern(m.mem, 1)
	want := bytes.Clone(m.mem)
	for _, f := range []failingRAMWriter{
		{writeErr: unix.ENOSPC}, {syncErr: unix.EIO},
	} {
		if err := writeRAM(f, m.mem); err == nil {
			t.Fatal("accepted failed RAM write/sync")
		}
		if !bytes.Equal(want, m.mem) {
			t.Fatal("failed write discarded RAM")
		}
	}
}

func TestPausedRAMRestoreFailureRetainsGateAndCanRetry(t *testing.T) {
	m := ramTestVM(t)
	m.mmio, _ = mmio.NewBus(nil, mmio.Config{})
	ramPattern(m.mem, 7)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	f := m.ramFile
	if err := f.Truncate(int64(len(want) / 2)); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err == nil {
		t.Fatal("truncated RAM restore succeeded")
	}
	if !m.paused || m.ramFile != f || m.ramRelease == nil {
		t.Fatal("failed restore released CPUs, backup, or gate")
	}
	if _, err := m.snapshotRAM(); err == nil {
		t.Fatal("snapshot accepted incomplete spilled RAM")
	}
	if err := m.Pause(); err != nil || m.ramFile != f {
		t.Fatalf("repeated Pause after restore failure: %v", err)
	}
	entered := make(chan struct{})
	go func() { release := m.mmio.Quiesce(); release(); close(entered) }()
	select {
	case <-entered:
		t.Fatal("restore failure released device gate")
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := f.WriteAt(want, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("successful retry did not release device gate")
	}
	if !bytes.Equal(want, m.mem) {
		t.Fatal("retry did not overwrite partially restored RAM exactly")
	}
}

func TestPausedRAMFailedSnapshotAndRestorePreservePause(t *testing.T) {
	m := ramTestVM(t)
	m.mmio, _ = mmio.NewBus(nil, mmio.Config{})
	ramPattern(m.mem, 8)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	f := m.ramFile
	// Capturing hardware fails without KVM, after the already-held gate is
	// recognized. The test would hang if capture tried to quiesce it again.
	done := make(chan error, 1)
	go func() { done <- m.SaveState(filepath.Join(t.TempDir(), "guest.snap")) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("saved a VM without hardware")
		}
	case <-time.After(time.Second):
		t.Fatal("SaveState nested the paused device gate")
	}
	if err := m.restoreSnapshot(&VMSnapshot{}); err == nil {
		t.Fatal("overwrote spilled VM")
	}
	if err := m.RestoreState("does-not-exist.snap"); err == nil {
		t.Fatal("accepted missing snapshot")
	}
	if !m.paused || m.ramFile != f || m.ramRelease == nil {
		t.Fatal("failed snapshot/restore changed spilled pause")
	}
	assertRAMNonresident(t, m.mem)
	if err := m.Resume(); err != nil || !bytes.Equal(want, m.mem) {
		t.Fatalf("resume after failed snapshot: %v", err)
	}
}

func TestSnapshotInternalPauseDoesNotSpillRAM(t *testing.T) {
	m := ramTestVM(t)
	ramPattern(m.mem, 4)
	want := bytes.Clone(m.mem)
	if err := m.SaveState(filepath.Join(t.TempDir(), "guest.snap")); err == nil {
		t.Fatal("saved VM without hardware")
	}
	if m.paused || m.ramFile != nil || m.ramRelease != nil || m.wakeEnabled || !bytes.Equal(want, m.mem) {
		t.Fatal("ordinary snapshot pause spilled RAM or failed to resume")
	}
}

func TestPausedRAMCompletedTrafficDoesNotWakeFuturePause(t *testing.T) {
	m := ramTestVM(t)
	for i := 0; i < 100; i++ {
		m.networkActivity()()
	}
	if err := m.Pause(PauseOptions{ToDisk: true, WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	startRAMWake(m)
	time.Sleep(20 * time.Millisecond)
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if !m.paused || m.ramFile == nil {
		t.Fatal("completed pre-pause traffic caused a spurious resume")
	}
}

func startRAMWake(m *VM) {
	m.startNetworkWake()
}

func TestPausedRAMNetworkWakeAtPauseBoundary(t *testing.T) {
	for _, pendingBeforePause := range []bool{false, true} {
		t.Run(map[bool]string{false: "during-pause", true: "before-pause"}[pendingBeforePause], func(t *testing.T) {
			m := ramTestVM(t)
			ramPattern(m.mem, 9)
			want := bytes.Clone(m.mem)
			var complete func()
			if pendingBeforePause {
				complete = m.networkActivity()
			}
			if err := m.Pause(PauseOptions{ToDisk: true, WakeOnNetwork: true}); err != nil {
				t.Fatal(err)
			}
			if !pendingBeforePause {
				complete = m.networkActivity()
			}
			startRAMWake(m)
			deadline := time.Now().Add(time.Second)
			for {
				m.snapshotMu.Lock()
				resumed := m.ramFile == nil
				m.snapshotMu.Unlock()
				if resumed {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("pending network receive failed to wake VM")
				}
				time.Sleep(time.Millisecond)
			}
			complete()
			if !bytes.Equal(m.mem, want) {
				t.Fatal("network wake did not restore RAM")
			}
		})
	}
}

// Configure a real net handler through its public MMIO transport, so its
// receive worker and cached mmap-backed queue pointers participate in the test.
func ramNetworkBus(t *testing.T, m *VM) (net.Conn, <-chan struct{}) {
	t.Helper()
	return ramNetworkBusWithSignal(t, m, nil)
}

type ramWriteSignalConn struct {
	net.Conn
	started chan struct{}
	once    sync.Once
}

func (c *ramWriteSignalConn) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	return c.Conn.Write(p)
}

func ramNetworkBusWithSignal(t *testing.T, m *VM, writeStarted chan struct{}) (net.Conn, <-chan struct{}) {
	t.Helper()
	backend, peer := net.Pipe()
	var host net.Conn = backend
	if writeStarted != nil {
		host = &ramWriteSignalConn{Conn: backend, started: writeStarted}
	}
	t.Cleanup(func() { _ = peer.Close() })
	delivered := make(chan struct{}, 1)
	var err error
	m.mmio, err = mmio.NewBus([]virtio.DeviceConfig{virtio.NetDevice{Backend: host}}, mmio.Config{
		MemAt: m.memoryAt, NetworkActivity: m.networkActivity,
		Notify: func(int) error { delivered <- struct{}{}; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	// One writable packed descriptor, with RX storage separate from the ring.
	binary.LittleEndian.PutUint64(m.mem[0x100:], 0x400)
	binary.LittleEndian.PutUint32(m.mem[0x108:], 2048)
	binary.LittleEndian.PutUint16(m.mem[0x10e:], virtq.DescFAvail|virtq.DescFWrite)
	addr := m.mmio.Devices()[0].Addr
	write := func(off uint64, value uint32) {
		t.Helper()
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], value)
		if _, err := m.mmio.HandleMMIO(addr+off, b[:], true); err != nil {
			t.Fatal(err)
		}
	}
	write(0x70, 3)
	write(0x24, 1)
	write(0x20, uint32(virtio.RequiredFeatures>>32))
	write(0x24, 0)
	write(0x20, uint32(virtio.RequiredFeatures&0xffffffff))
	write(0x70, 11)
	write(0x30, 0)
	write(0x38, 1)
	write(0x80, 0x100)
	write(0x90, 0x200)
	write(0xa0, 0x204)
	write(0x44, 1)
	if writeStarted != nil {
		write(0x30, 1)
		write(0x38, 1)
		write(0x80, 0x300)
		write(0x90, 0x320)
		write(0xa0, 0x324)
		write(0x44, 1)
	}
	write(0x70, 15)
	return peer, delivered
}

func TestPausedRAMTriggeringNetworkPacketIsDeliveredAfterRestore(t *testing.T) {
	m := ramTestVM(t)
	ramPattern(m.mem, 3)
	// Event flags must request interrupts.
	clear(m.mem[0x200:0x208])
	peer, delivered := ramNetworkBus(t, m)
	want := bytes.Clone(m.mem)
	if err := m.Pause(PauseOptions{ToDisk: true, WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	startRAMWake(m)
	packet := []byte("the first packet must survive the pause")
	if _, err := peer.Write(packet); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("triggering packet was not delivered after network wake")
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if m.ramFile != nil || m.paused || !bytes.Equal(m.mem[0x400+10:0x400+10+len(packet)], packet) {
		t.Fatal("network wake or triggering packet contents are incorrect")
	}
	if !bytes.Equal(want[0x1000:], m.mem[0x1000:]) {
		t.Fatal("network wake failed to restore untouched RAM")
	}
}

func TestPausedRAMDeviceReceiveStaysGatedUntilManualResume(t *testing.T) {
	m := ramTestVM(t)
	peer, delivered := ramNetworkBus(t, m)
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	startRAMWake(m)
	packet := []byte("buffered while spilled")
	if _, err := peer.Write(packet); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
		t.Fatal("receive accessed discarded RAM before Resume")
	case <-time.After(20 * time.Millisecond):
	}
	assertRAMNonresident(t, m.mem)
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("manual Resume did not release buffered packet")
	}
	if !bytes.Equal(m.mem[0x400+10:0x400+10+len(packet)], packet) {
		t.Fatal("manual Resume lost packet or cached queue mapping")
	}
}

func TestPausedRAMCloseWhileNetworkReceiveWaitsForGate(t *testing.T) {
	m := ramTestVM(t)
	peer, _ := ramNetworkBus(t, m)
	if err := m.Pause(PauseOptions{ToDisk: true, WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	f := m.ramFile
	// No wake worker yet: the packet is buffered at the locked guest I/O gate.
	if _, err := peer.Write([]byte("pending")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for m.networkPending.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("packet never reached guest gate")
		}
		time.Sleep(time.Millisecond)
	}
	startRAMWake(m)
	// Force a queued wake to wait for snapshotMu while Close owns it.
	m.snapshotMu.Lock()
	done := make(chan error, 1)
	go func() { done <- m.Close() }()
	m.snapshotMu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close deadlocked with network wake/blocked device")
	}
	if m.mem != nil || m.ramFile != nil || m.ramRelease != nil || m.networkPending.Load() != 0 {
		t.Fatal("Close leaked guest memory, RAM file, gate, or receive worker")
	}
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close leaked RAM descriptor: %v", err)
	}
	if err := m.Resume(); !errors.Is(err, ErrVMClosed) {
		t.Fatalf("Resume after Close: %v", err)
	}
	if _, err := m.memoryAt(0, 1); !errors.Is(err, ErrVMClosed) {
		t.Fatalf("guest RAM access after Close: %v", err)
	}
}

func TestPausedRAMConcurrentLifecycle(t *testing.T) {
	m := ramTestVM(t)
	startRAMWake(m)
	var wg sync.WaitGroup
	for worker := 0; worker < 3; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				for _, op := range []func() error{
					func() error { return m.Pause(PauseOptions{ToDisk: true, WakeOnNetwork: true}) },
					func() error { return m.Pause() },
					m.Resume,
				} {
					if err := op(); err != nil && !errors.Is(err, ErrVMClosed) {
						t.Error(err)
					}
				}
				m.networkActivity()()
			}
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); _ = m.Close() }()
	wg.Wait()
}

func TestPausedRAMCloseSignalsShutdownBeforeWakingCPU(t *testing.T) {
	m := ramTestVM(t)
	if err := m.Pause(); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		m.waitIfPaused()
		done <- isShutdown(m.doneC)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		m.pauseMu.Lock()
		waiting := m.pausedCPU == 1
		m.pauseMu.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("CPU did not acknowledge pause")
		}
		time.Sleep(time.Millisecond)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case closed := <-done:
		if !closed {
			t.Fatal("Close woke a CPU before marking VM closed")
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not wake waiting CPU")
	}
}

func TestPausedRAMRejectsActualVSockBeforeChangingState(t *testing.T) {
	m := ramTestVM(t)
	backend, err := virtio.OpenVSOCK(1024, filepath.Join(t.TempDir(), "vm.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	m.mmio, err = mmio.NewBus([]virtio.DeviceConfig{
		virtio.VSockDevice{GuestCID: 3, Backend: backend},
	}, mmio.Config{MemAt: m.memoryAt})
	if err != nil {
		t.Fatal(err)
	}
	ramPattern(m.mem, 10)
	want := bytes.Clone(m.mem)
	// No SnapshotConfig metadata: admission must inspect installed devices.
	if m.snapshotConfig.VSOCKPort != 0 {
		t.Fatal("test unexpectedly configured VSock snapshot metadata")
	}
	if err := m.Pause(PauseOptions{ToDisk: true}); err == nil || !strings.Contains(err.Error(), "VSock") {
		t.Fatalf("Pause did not reject actual VSock device: %v", err)
	}
	if m.paused || m.wakeEnabled || m.wakeArmed.Load() || m.ramFile != nil || m.ramRelease != nil || !bytes.Equal(want, m.mem) {
		t.Fatal("rejected VSock pause changed VM state or RAM")
	}
	if err := m.Pause(); err != nil {
		t.Fatalf("ordinary pause rejected VSock: %v", err)
	}
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	release := m.mmio.Quiesce()
	release()
}

func TestPausedRAMCloseInterruptsBlockedNetworkTransmit(t *testing.T) {
	m := ramTestVM(t)
	started := make(chan struct{})
	_, _ = ramNetworkBusWithSignal(t, m, started)
	packet := []byte("a packet whose host peer never reads")
	copy(m.mem[0x1000+10:], packet)
	binary.LittleEndian.PutUint64(m.mem[0x300:], 0x1000)
	binary.LittleEndian.PutUint32(m.mem[0x308:], uint32(10+len(packet)))
	binary.LittleEndian.PutUint16(m.mem[0x30e:], virtq.DescFAvail)
	if _, err := m.mmio.HandleMMIO(m.mmio.Devices()[0].Addr+0x50, []byte{1, 0, 0, 0}, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("TX worker did not enter backend Write")
	}
	done := make(chan error, 1)
	go func() { done <- m.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close drained the gate before interrupting blocked backend Write")
	}
	if m.mem != nil {
		t.Fatal("Close did not release RAM after TX worker shutdown")
	}
}
