package mmio

import (
	"testing"
	"time"
)

func TestStopAccessRejectsGatedQueueWithoutTouchingRAM(t *testing.T) {
	b, h, _ := snapshotTestBus(t)
	release := b.Quiesce()
	states := readySnapshot(b)
	if err := b.RestoreDeviceState(states); err != nil {
		release()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- h.queues[0].WithAccess(func() error {
			t.Error("closed queue touched guest RAM")
			return nil
		})
	}()
	b.StopAccess()
	release()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("closed queue accepted I/O")
		}
	case <-time.After(time.Second):
		t.Fatal("closed queue remained blocked on I/O gate")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}
