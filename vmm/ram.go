//go:build linux

package vmm

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// ProtectMemory permanently prevents this VM's RAM from being persisted.
// Call before sending any sensitive bytes to the vsock bridge.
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
	swaps, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return fmt.Errorf("check host swap: %w", err)
	}
	if len(strings.Fields(string(swaps))) != 5 {
		return fmt.Errorf("disable host swap before injecting sensitive files")
	}
	if err := unix.Madvise(m.mem, unix.MADV_DONTDUMP); err != nil {
		return fmt.Errorf("exclude guest RAM from core dumps: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("disable daemon core dumps: %w", err)
	}
	m.memoryOnly = true
	return nil
}

// All RAM lifecycle methods require snapshotMu. The anonymous mapping remains
// installed in KVM and virtqueues; only its physical pages are discarded.
func (m *VM) spillRAM() error {
	if m.memoryOnly {
		return fmt.Errorf("disk-backed pause is disabled after sensitive file injection")
	}
	if m.ramFile != nil || len(m.mem) == 0 {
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
	if err := writeRAM(f, m.mem); err != nil {
		_ = f.Close()
		m.releaseRAMGate()
		return err
	}
	m.ramFile = f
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
	if _, err := io.Copy(f, bytes.NewReader(mem)); err != nil {
		return fmt.Errorf("write paused RAM: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync paused RAM: %w", err)
	}
	return nil
}

func (m *VM) readPausedRAM(dst []byte) error {
	_, err := io.ReadFull(io.NewSectionReader(m.ramFile, 0, int64(len(dst))), dst)
	if err != nil {
		return fmt.Errorf("restore paused RAM: %w", err)
	}
	return nil
}

func (m *VM) snapshotRAM() ([]byte, error) {
	if m.memoryOnly {
		return nil, fmt.Errorf("snapshots are disabled after sensitive file injection")
	}
	if m.ramFile == nil {
		return append([]byte(nil), m.mem...), nil
	}
	mem := make([]byte, len(m.mem))
	if err := m.readPausedRAM(mem); err != nil {
		return nil, err
	}
	return mem, nil
}

func (m *VM) resumeRAM() error {
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if m.ramFile != nil {
		if err := m.readPausedRAM(m.mem); err != nil {
			return err
		}
		if m.balloon != nil {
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
					slog.Error("network resume", "error", err)
				}
			}
			m.snapshotMu.Unlock()
		}
	}
}
