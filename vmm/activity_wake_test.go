//go:build linux && amd64

package vmm

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"
)

func TestPausedNetworkWakePolicyUpdates(t *testing.T) {
	m := ramTestVM(t)
	startRAMWake(m)
	if err := m.SetPausedNetworkWake(true); err != nil || m.IsPaused() {
		t.Fatalf("setting wake policy paused a running VM: %v", err)
	}
	if err := m.Pause(PauseOptions{WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetPausedNetworkWake(false); err != nil {
		t.Fatal(err)
	}
	m.networkActivity()()
	time.Sleep(20 * time.Millisecond)
	if !m.IsPaused() {
		t.Fatal("disabled network wake resumed the VM")
	}
	// A frame arriving while wake is disabled must wake when the policy is
	// enabled, even if it is waiting at the paused device gate.
	release := m.networkActivity()
	defer release()
	if err := m.SetPausedNetworkWake(true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for m.IsPaused() {
		if time.Now().After(deadline) {
			t.Fatal("enabling wake did not process a pending network frame")
		}
		time.Sleep(time.Millisecond)
	}
	if err := m.SetPausedNetworkWake(false); err != nil || m.IsPaused() {
		t.Fatalf("stale policy update re-paused a running VM: %v", err)
	}
}

func TestSpillPausedRAMFailureStillAllowsNetworkWake(t *testing.T) {
	m := ramTestVM(t)
	startRAMWake(m)
	ramPattern(m.mem, 3)
	want := bytes.Clone(m.mem)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if err := m.Pause(PauseOptions{WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	if paused, err := m.SpillPausedRAM(); err == nil || !paused {
		t.Fatalf("spill failure not reported: paused=%v err=%v", paused, err)
	}
	if !m.IsPaused() || !bytes.Equal(want, m.mem) {
		t.Fatal("spill failure changed RAM or resumed VM")
	}
	m.networkActivity()()
	deadline := time.Now().Add(time.Second)
	for m.IsPaused() {
		if time.Now().After(deadline) {
			t.Fatal("failed spill disabled network wake")
		}
		time.Sleep(time.Millisecond)
	}
}
