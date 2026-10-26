package mmio

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"kube-vm/virtio"
	"kube-vm/virtio/virtq"
)

type resetTestHandler struct {
	snapshotHandler
	resets int
}

func (h *resetTestHandler) NewHandler() (virtio.DeviceHandler, error) { return h, nil }
func (h *resetTestHandler) ResetQueues() error {
	h.check()
	h.resets++
	return nil
}

func TestResetDrainsOutsideDeviceMutexAndInvalidatesQueues(t *testing.T) {
	mem := make([]byte, 4096)
	h := &resetTestHandler{snapshotHandler: snapshotHandler{
		typ: virtio.BlockDeviceID, queues: make(map[int]*virtq.Queue), notify: make(map[int]<-chan struct{}),
	}}
	b, err := NewBus([]virtio.DeviceConfig{h}, Config{MemAt: func(addr uint64, size int) ([]byte, error) {
		if addr > uint64(len(mem)) || size < 0 || uint64(size) > uint64(len(mem))-addr {
			return nil, errors.New("outside guest memory")
		}
		return mem[int(addr) : int(addr)+size], nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	d := b.dev[0]
	h.check = func() {
		if !d.mu.TryLock() {
			t.Error("reset callback holds device mutex")
			return
		}
		d.mu.Unlock()
		if !b.ioGate.TryRLock() {
			t.Error("reset callback holds exclusive gate")
			return
		}
		b.ioGate.RUnlock()
	}
	configure := func() *virtq.Queue {
		d.mu.Lock()
		d.state.status = configuringQueues
		d.state.queue[0] = queueState{NumDesc: 4, DescAddr: 0x100, DriverAddr: 0x200, DeviceAddr: 0x204}
		d.mu.Unlock()
		value := make([]byte, 4)
		binary.LittleEndian.PutUint32(value, 1)
		if err := d.HandleMMIO(regQueueReady, value, true); err != nil {
			t.Fatal(err)
		}
		return h.queues[0]
	}
	old := configure()
	oldNotify := h.notify[0]
	binary.LittleEndian.PutUint64(mem[0x100:], 0x300)
	binary.LittleEndian.PutUint32(mem[0x108:], 1)
	binary.LittleEndian.PutUint16(mem[0x10c:], 7)
	binary.LittleEndian.PutUint16(mem[0x10e:], virtq.DescFAvail|virtq.DescFWrite)

	entered, resume := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	completed := make(chan error, 1)
	go func() {
		completed <- old.WithAccess(func() error {
			c, err := old.Next()
			if err != nil || c == nil {
				return errors.New("missing request")
			}
			close(entered)
			<-resume
			// Release invokes Notify, which must acquire d.mu while reset waits.
			return c.Release(1)
		})
	}()
	<-entered
	reset := make(chan error, 1)
	go func() { reset <- d.HandleMMIO(regStatus, make([]byte, 4), true) }()
	deadline := time.Now().Add(time.Second)
	for d.queueEpoch.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if d.queueEpoch.Load() == 0 {
		t.Fatal("reset did not invalidate queue before waiting for I/O")
	}
	if !d.mu.TryLock() {
		t.Fatal("reset holds device mutex while waiting for the gate")
	}
	d.mu.Unlock()
	retired := make(chan error, 1)
	go func() {
		retired <- old.WithAccess(func() error {
			t.Error("pending retired owner touched guest memory")
			return nil
		})
	}()
	select {
	case <-reset:
		t.Fatal("reset returned before in-flight completion")
	default:
	}
	read := make(chan error, 1)
	go func() { read <- d.HandleMMIO(regStatus, make([]byte, 4), false) }()
	select {
	case <-read:
		t.Fatal("concurrent MMIO passed incomplete reset")
	default:
	}
	close(resume)
	for _, done := range []<-chan error{completed, reset, read} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("reset/completion deadlock")
		}
	}
	select {
	case err := <-retired:
		if err == nil {
			t.Fatal("pending retired owner was not rejected")
		}
	case <-time.After(time.Second):
		t.Fatal("pending retired owner remained blocked behind reset")
	}
	if h.resets != 1 || d.state != (deviceState{}) || len(d.queues) != 0 || len(d.qC) != 0 {
		t.Fatal("reset retained old state or queues")
	}
	if err := old.WithAccess(func() error { t.Error("retired queue touched guest memory"); return nil }); err == nil {
		t.Fatal("retired queue was not rejected")
	}
	if _, ok := <-oldNotify; ok {
		t.Fatal("retired notification channel remains open")
	}
	if newQueue := configure(); newQueue == old {
		t.Fatal("queue reinitialization reused retired queue")
	}
}
