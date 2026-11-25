//go:build linux

package vmm

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"kube-vm/pkg/memorycrypt"

	"golang.org/x/sys/unix"
)

// ProtectMemory locks guest RAM against host swap and prevents unencrypted
// persistence. Call before sending any sensitive bytes to the vsock bridge.
func (m *VM) ProtectMemory() error {
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if m.ramFile != nil || m.IsPaused() {
		return fmt.Errorf("resume the VM before injecting sensitive files")
	}
	if err := m.lockSensitiveRAM(); err != nil {
		return err
	}
	m.memoryOnly = true
	return nil
}

func (m *VM) lockSensitiveRAM() error {
	// Linux mlocks are not reference-counted. Never undo an existing lock on
	// repeated injection or a retry after partial authenticated restoration.
	if m.ramLocked {
		return nil
	}
	if err := unix.Mlock(m.mem); err != nil {
		_ = unix.Munlock(m.mem)
		return fmt.Errorf("lock guest RAM against host swap: %w", err)
	}
	if err := unix.Madvise(m.mem, unix.MADV_DONTDUMP); err != nil {
		_ = unix.Munlock(m.mem)
		return fmt.Errorf("exclude guest RAM from core dumps: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		_ = unix.Munlock(m.mem)
		return fmt.Errorf("disable daemon core dumps: %w", err)
	}
	m.ramLocked = true
	return nil
}

// IsMemoryProtected reports the irreversible sensitive-injection guard.
func (m *VM) IsMemoryProtected() bool {
	if m == nil {
		return false
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	return m.memoryOnly
}

// All RAM lifecycle methods require snapshotMu. The anonymous mapping remains
// installed in KVM and virtqueues; only its physical pages are discarded.
func (m *VM) spillRAM() error {
	return m.spillRAMWithOptions(false)
}

func (m *VM) spillRAMWithOptions(noEncryption bool) error {
	if m.memoryOnly && (noEncryption || !memorycrypt.Default.Enabled()) {
		return fmt.Errorf("disk-backed pause is disabled after sensitive file injection")
	}
	if m.ramFile != nil {
		if m.ramEncrypted != (!noEncryption && memorycrypt.Default.Configured()) {
			return fmt.Errorf("resume the VM before changing paused RAM encryption")
		}
		return nil
	}
	if len(m.mem) == 0 {
		return nil
	}
	if m.mmio != nil {
		m.ramRelease = m.mmio.Quiesce()
	}
	f, err := os.CreateTemp("", ".kube-vm-ram-*")
	if err != nil {
		m.releaseRAMGate()
		return fmt.Errorf("create paused RAM file: %w", err)
	}
	// Keep only the private descriptor, including on crashes or failed restores.
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		m.releaseRAMGate()
		return fmt.Errorf("unlink paused RAM file: %w", err)
	}
	if err := writeRAMWithOptions(f, m.mem, noEncryption); err != nil {
		_ = f.Close()
		m.releaseRAMGate()
		return err
	}
	m.ramFile = f
	m.ramEncrypted = !noEncryption && memorycrypt.Default.Enabled()
	if m.memoryOnly {
		// MADV_DONTNEED cannot discard mlocked pages. Erase plaintext WHILE
		// locked before unlocking so there is no swap window. The authenticated
		// backup and I/O gate are already retained on all subsequent failures.
		clear(m.mem)
		if err := unix.Munlock(m.mem); err != nil {
			return fmt.Errorf("unlock erased paused RAM: %w", err)
		}
		m.ramLocked = false
	}
	// Retain the file and gate even if madvise fails: a partial discard must
	// never allow CPUs or devices to observe incomplete RAM.
	if err := unix.Madvise(m.mem, unix.MADV_DONTNEED); err != nil {
		return fmt.Errorf("release paused RAM: %w", err)
	}
	return nil
}

func writeRAM(f interface {
	io.Writer
	Sync() error
}, mem []byte) error {
	return writeRAMWithOptions(f, mem, false)
}

func writeRAMWithOptions(f interface {
	io.Writer
	Sync() error
}, mem []byte, noEncryption bool) error {
	w, err := memorycrypt.Default.WriterWithOptions(f, noEncryption)
	if err != nil {
		return fmt.Errorf("encrypt paused RAM: %w", err)
	}
	if _, err := io.Copy(w, bytes.NewReader(mem)); err != nil {
		return fmt.Errorf("write paused RAM: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("finish encrypted paused RAM: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync paused RAM: %w", err)
	}
	return nil
}

func (m *VM) readPausedRAM(dst []byte) error {
	info, err := m.ramFile.Stat()
	if err != nil {
		return err
	}
	r, err := memorycrypt.Default.Reader(io.NewSectionReader(m.ramFile, 0, info.Size()), m.memoryOnly || m.ramEncrypted)
	if err != nil {
		return err
	}
	_, err = io.ReadFull(r, dst)
	if err != nil {
		return fmt.Errorf("restore paused RAM: %w", err)
	}
	var trailer [1]byte
	if n, err := r.Read(trailer[:]); n != 0 || err != io.EOF {
		return fmt.Errorf("invalid paused RAM trailer: %v", err)
	}
	return nil
}

func (m *VM) snapshotRAM() ([]byte, error) {
	if m.memoryOnly && !memorycrypt.Default.Enabled() {
		return nil, fmt.Errorf("snapshots are disabled after sensitive file injection")
	}
	if m.ramFile == nil {
		return append([]byte(nil), m.mem...), nil
	}
	mem := make([]byte, len(m.mem))
	if err := m.readPausedRAM(mem); err != nil {
		clear(mem)
		return nil, err
	}
	return mem, nil
}

func (m *VM) resumeRAM() error {
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if m.ramFile != nil {
		if m.memoryOnly {
			if err := m.lockSensitiveRAM(); err != nil {
				return err
			}
		}
		if err := m.readPausedRAM(m.mem); err != nil {
			return err
		}
		// Protected mappings must remain entirely mlocked. Balloon pages are
		// guest-owned free pages, but MADV_DONTNEED cannot discard locked pages.
		// Retain those pages rather than unlocking RAM or blocking safe resume.
		if m.balloon != nil && !m.memoryOnly {
			if err := m.balloon.Reclaim(); err != nil {
				return err
			}
		}
		m.closeRAMFile()
	}
	m.wakeArmed.Store(false)
	m.wakeRequested.Store(false)
	m.wakeEnabled = false
	m.releaseRAMGate()
	return m.resume()
}

func (m *VM) releaseRAMGate() {
	if m.ramRelease != nil {
		m.ramRelease()
		m.ramRelease = nil
	}
}

func (m *VM) closeRAMFile() {
	if m.ramFile != nil {
		_ = m.ramFile.Close()
		m.ramFile = nil
		m.ramEncrypted = false
	}
}

func (m *VM) signalNetworkWake() {
	select {
	case m.wakeC <- struct{}{}:
	default:
	}
}

func (m *VM) networkActivity() func() {
	m.networkPending.Add(1)
	if m.wakeArmed.Load() {
		m.wakeRequested.Store(true)
		m.signalNetworkWake()
	}
	return func() { m.networkPending.Add(-1) }
}

func (m *VM) startNetworkWake() {
	m.wakeDone = make(chan struct{})
	go m.networkWakeLoop()
}

func (m *VM) networkWakeLoop() {
	defer close(m.wakeDone)
	for {
		select {
		case <-m.doneC:
			return
		case <-m.wakeC:
			m.snapshotMu.Lock()
			if !isShutdown(m.doneC) && m.wakeEnabled && m.wakeRequested.Swap(false) {
				if err := m.resumeRAM(); err != nil {
					m.logger().Error("Failed to resume VM on network activity", "error", err)
				} else {
					m.logger().Info("VM resumed by network activity")
				}
			}
			m.snapshotMu.Unlock()
		}
	}
}
