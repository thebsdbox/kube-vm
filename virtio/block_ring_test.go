package virtio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"kube-vm/virtio/virtq"
)

type fakeBlockRing struct {
	storage *syncStorage
	batches []int
	result  func(int, blockRingOp) int32
	entered chan struct{}
	resume  chan struct{}
	closed  int
}

func (f *fakeBlockRing) Execute(ops []blockRingOp) []int32 {
	f.batches = append(f.batches, len(ops))
	if f.entered != nil {
		close(f.entered)
		<-f.resume
	}
	results := make([]int32, len(ops))
	// Simulate genuinely out-of-order kernel completions.
	for i := len(ops) - 1; i >= 0; i-- {
		op := ops[i]
		if f.result != nil {
			results[i] = f.result(i, op)
			continue
		}
		var n int
		var err error
		switch op.op {
		case blkTIn:
			n, err = f.storage.ReadAt(op.data, op.offset)
		case blkTOut:
			n, err = f.storage.WriteAt(op.data, op.offset)
		case blkTFlush:
			err = f.storage.Sync()
		}
		results[i] = int32(n)
		if err != nil {
			results[i] = -int32(syscall.EIO)
		}
	}
	return results
}

func (f *fakeBlockRing) Close() error { f.closed++; return nil }

type ringTestRequest struct {
	op     uint32
	sector uint64
	data   []byte
}

func ringTestQueue(requests []ringTestRequest, cfg virtq.Config) (*virtq.Queue, []virtq.Desc, [][]byte) {
	var ring []virtq.Desc
	var buffers [][]byte
	var statuses [][]byte
	for i, request := range requests {
		hdr := make([]byte, 16)
		binary.LittleEndian.PutUint32(hdr, request.op)
		binary.LittleEndian.PutUint64(hdr[8:], request.sector)
		status := []byte{0xff}
		statuses = append(statuses, status)
		for j, b := range [][]byte{hdr, request.data, status} {
			flags := uint16(virtq.DescFAvail | virtq.DescFNext)
			if j == 2 {
				flags = virtq.DescFAvail | virtq.DescFWrite
			} else if j == 1 && request.op == blkTIn {
				flags |= virtq.DescFWrite
			}
			// Real, nonoverlapping guest address ranges, not slice indexes.
			ring = append(ring, virtq.Desc{Addr: uint64(len(buffers)+1) << 20,
				Len: uint32(len(b)), ID: uint16(i + 1), Flags: flags})
			buffers = append(buffers, b)
		}
	}
	cfg.MemAt = func(addr uint64, length int) ([]byte, error) {
		i := int(addr>>20) - 1
		if i < 0 || i >= len(buffers) {
			return nil, errors.New("invalid guest buffer")
		}
		return buffers[i], nil
	}
	return virtq.New(ring, new(virtq.EventSuppress), nil, cfg), ring, statuses
}

func fakeRingHandler(depth int) (*blockHandler, *fakeBlockRing) {
	s := &syncStorage{buf: make([]byte, 2<<20)}
	f := &fakeBlockRing{storage: s}
	return &blockHandler{cfg: BlockDevice{Storage: s, IOUringQueueDepth: depth},
		r: s, w: s, s: s, ring: f, stop: make(chan struct{})}, f
}

func TestBlockRingBatchDepthAndInOrderCompletion(t *testing.T) {
	h, f := fakeRingHandler(2)
	var requests []ringTestRequest
	for i := 0; i < 5; i++ {
		requests = append(requests, ringTestRequest{blkTOut, uint64(i), []byte{byte(i + 1)}})
	}
	releases := 0
	gateEntries, gateExits := 0, 0
	var ring []virtq.Desc
	q, desc, statuses := ringTestQueue(requests, virtq.Config{
		BeginAccess: func() func() {
			if gateEntries != gateExits {
				t.Fatal("nested queue access")
			}
			gateEntries++
			return func() { gateExits++ }
		},
		Notify: func() error {
			releases++
			if gateEntries != gateExits+1 {
				t.Error("completion published outside the gate")
			}
			if ring[(releases-1)*3].ID != uint16(releases) {
				t.Errorf("completion %d published out of order", releases)
			}
			return nil
		}})
	ring = desc
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.batches, []int{2, 2, 1}) || releases != 5 {
		t.Fatalf("batches=%v releases=%d", f.batches, releases)
	}
	if gateEntries != 3 || gateExits != 3 {
		t.Fatalf("gate must be released after each finite batch: entries=%d exits=%d", gateEntries, gateExits)
	}
	for i, status := range statuses {
		if status[0] != blkSOK || f.storage.buf[i*512] != byte(i+1) {
			t.Fatalf("request %d failed", i)
		}
	}
}

func TestBlockRingOverlapAndFlushBarriers(t *testing.T) {
	h, f := fakeRingHandler(8)
	data := make([]byte, 4)
	q, _, statuses := ringTestQueue([]ringTestRequest{
		{blkTOut, 0, []byte("test")}, {blkTIn, 0, data},
		{blkTFlush, 0, nil}, {blkTOut, 1, []byte("next")},
	}, virtq.Config{})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.batches, []int{1, 1, 1, 1}) || string(data) != "test" || !f.storage.syncCalled {
		t.Fatalf("batches=%v data=%q flush=%v", f.batches, data, f.storage.syncCalled)
	}
	for _, status := range statuses {
		if status[0] != blkSOK {
			t.Fatal("barrier operation failed")
		}
	}
}

func TestBlockRingGuestBufferAliasBarrier(t *testing.T) {
	h, f := fakeRingHandler(8)
	copy(f.storage.buf, "test")
	q, ring, statuses := ringTestQueue([]ringTestRequest{
		{blkTIn, 0, make([]byte, 4)}, {blkTOut, 1, make([]byte, 4)},
	}, virtq.Config{})
	// The second write consumes the first read's output in guest memory,
	// despite the two requests accessing disjoint file ranges.
	ring[4].Addr = ring[1].Addr
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.batches, []int{1, 1}) || string(f.storage.buf[512:516]) != "test" ||
		statuses[0][0] != blkSOK || statuses[1][0] != blkSOK {
		t.Fatal("guest memory dependency was not serialized")
	}
}

func TestBlockRingReadOnlyValidation(t *testing.T) {
	h, f := fakeRingHandler(8)
	h.w, h.s = nil, nil
	q, _, statuses := ringTestQueue([]ringTestRequest{
		{blkTOut, 0, []byte("bad")}, {blkTFlush, 0, nil}, {blkTIn, 1, make([]byte, 4)},
	}, virtq.Config{})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if statuses[0][0] != blkSUnsupp || statuses[1][0] != blkSUnsupp || statuses[2][0] != blkSOK ||
		!reflect.DeepEqual(f.batches, []int{1}) {
		t.Fatal("read-only validation bypassed")
	}
}

func TestBlockRingShortIOErrorsAndFallbackMetrics(t *testing.T) {
	h, f := fakeRingHandler(8)
	h.cfg.Metrics = NewBlockMetrics("test", 2<<20, false)
	f.result = func(i int, op blockRingOp) int32 {
		switch i {
		case 0:
			copy(op.data, "ab")
			return 2
		case 1:
			return -int32(syscall.EIO)
		default:
			return -int32(syscall.EOPNOTSUPP)
		}
	}
	data := make([]byte, 4)
	q, ring, statuses := ringTestQueue([]ringTestRequest{
		{blkTIn, 0, data}, {blkTOut, 1, []byte("fail")}, {blkTOut, 2, []byte("pass")},
	}, virtq.Config{})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, []byte{'a', 'b', 0, 0}) || ring[0].Len != 3 ||
		statuses[0][0] != blkSIOErr || statuses[1][0] != blkSIOErr || statuses[2][0] != blkSOK {
		t.Fatal("partial/error/fallback completion mismatch")
	}
	stats := h.cfg.Metrics.Snapshot()
	if stats.ReadBytes != 2 || stats.WriteBytes != 4 || stats.Errors != 2 ||
		stats.CompletedOps != 3 || stats.InFlight != 0 || stats.ReadOps != 1 || stats.WriteOps != 2 {
		t.Fatalf("metrics=%+v", stats)
	}
}

func TestBlockRingScatterGatherAndShortWrite(t *testing.T) {
	h, f := fakeRingHandler(8)
	h.cfg.Metrics = NewBlockMetrics("test", 2<<20, false)
	for _, op := range []uint32{blkTOut, blkTIn} {
		hdr := make([]byte, 16)
		binary.LittleEndian.PutUint32(hdr, op)
		buffers := [][]byte{hdr, []byte("ab"), []byte("cd"), {0xff}}
		if op == blkTIn {
			clear(buffers[1])
			clear(buffers[2])
		}
		ring := make([]virtq.Desc, len(buffers))
		for i, b := range buffers {
			flags := uint16(virtq.DescFAvail | virtq.DescFNext)
			if i == len(buffers)-1 {
				flags = virtq.DescFAvail | virtq.DescFWrite
			} else if i != 0 && op == blkTIn {
				flags |= virtq.DescFWrite
			}
			ring[i] = virtq.Desc{Addr: uint64(i), Len: uint32(len(b)), Flags: flags}
		}
		q := virtq.New(ring, nil, nil, virtq.Config{MemAt: func(addr uint64, _ int) ([]byte, error) {
			return buffers[addr], nil
		}})
		if err := h.handle(q); err != nil {
			t.Fatal(err)
		}
		if buffers[3][0] != blkSOK || string(append(buffers[1], buffers[2]...)) != "abcd" {
			t.Fatal("scatter/gather data or status mismatch")
		}
		wantLen := uint32(1)
		if op == blkTIn {
			wantLen = 5
		}
		if ring[0].Len != wantLen {
			t.Fatal("scatter/gather used length mismatch")
		}
	}
	f.result = func(_ int, _ blockRingOp) int32 { return 2 }
	q, _, statuses := ringTestQueue([]ringTestRequest{{blkTOut, 1, []byte("test")}}, virtq.Config{})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if stats := h.cfg.Metrics.Snapshot(); statuses[0][0] != blkSIOErr || stats.WriteBytes != 6 ||
		stats.ReadBytes != 4 || stats.Errors != 1 || stats.CompletedOps != 3 {
		t.Fatalf("short write accounting: %+v status=%d", stats, statuses[0][0])
	}
}

func TestBlockRingMalformedAndOversizeFallback(t *testing.T) {
	h, f := fakeRingHandler(8)
	h.cfg.Metrics = NewBlockMetrics("test", 2<<20, false)
	q, ring, statuses := ringTestQueue([]ringTestRequest{
		{blkTOut, 0, []byte("first")}, {blkTOut, 1, make([]byte, blockRingMaxBytes+1)},
		{blkTIn, ^uint64(0), make([]byte, 4)}, {blkTGetID, 0, nil},
	}, virtq.Config{})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.batches, []int{1}) || statuses[1][0] != blkSOK ||
		statuses[2][0] != blkSIOErr || statuses[3][0] != blkSUnsupp {
		t.Fatalf("batches=%v statuses=%v", f.batches, statuses)
	}
	for i := range statuses {
		if ring[i*3].Flags&virtq.DescFUsed == 0 {
			t.Fatal("missing completion")
		}
	}
}

func TestBlockRingDrainsBeforeQueueAndNotifyErrors(t *testing.T) {
	for _, notifyError := range []bool{false, true} {
		t.Run(map[bool]string{false: "queue", true: "notify"}[notifyError], func(t *testing.T) {
			h, f := fakeRingHandler(8)
			h.cfg.Metrics = NewBlockMetrics("test", 2<<20, false)
			q, ring, statuses := ringTestQueue([]ringTestRequest{
				{blkTOut, 0, []byte("one")}, {blkTOut, 1, []byte("two")},
			}, virtq.Config{Notify: func() error {
				if notifyError {
					return io.ErrClosedPipe
				}
				return nil
			}})
			if !notifyError {
				ring[5].Flags |= virtq.DescFNext
			}
			if err := h.handle(q); err == nil {
				t.Fatal("expected error")
			}
			if f.storage.buf[0] != 'o' || statuses[0][0] != blkSOK || h.cfg.Metrics.Snapshot().InFlight != 0 {
				t.Fatal("pending batch was not drained")
			}
			if notifyError && (statuses[1][0] != blkSOK || ring[3].Flags&virtq.DescFUsed == 0) {
				t.Fatal("notify failure lost later completion")
			}
		})
	}
}

func TestBlockRingSnapshotGateAndShutdown(t *testing.T) {
	h, f := fakeRingHandler(2)
	f.entered, f.resume = make(chan struct{}), make(chan struct{})
	var gate sync.RWMutex
	q, _, _ := ringTestQueue([]ringTestRequest{{blkTOut, 0, []byte("test")}}, virtq.Config{
		BeginAccess: func() func() { gate.RLock(); return gate.RUnlock },
	})
	notify := make(chan struct{}, 1)
	notify <- struct{}{}
	if err := h.QueueReady(0, q, notify); err != nil {
		t.Fatal(err)
	}
	<-f.entered
	snapshot := make(chan struct{})
	go func() { gate.Lock(); close(snapshot); gate.Unlock() }()
	closed := make(chan error, 1)
	go func() { closed <- h.Close() }()
	select {
	case <-snapshot:
		t.Fatal("snapshot passed outstanding I/O")
	case <-closed:
		t.Fatal("close passed outstanding I/O")
	case <-time.After(10 * time.Millisecond):
	}
	close(f.resume)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("close waited for notification rather than draining")
	}
	<-snapshot
	if f.closed != 1 {
		t.Fatalf("backend close count=%d", f.closed)
	}
	if err := h.Close(); err != nil || f.closed != 1 {
		t.Fatal("close is not idempotent")
	}
	if err := h.QueueReady(0, q, notify); err == nil {
		t.Fatal("closed handler accepted a queue")
	}
}

func TestBlockRingCloseWithoutQueue(t *testing.T) {
	h, f := fakeRingHandler(2)
	if err := h.Close(); err != nil || f.closed != 1 {
		t.Fatal("unstarted backend leaked")
	}
}

func TestBlockRingResetDrainsAndRestartsQueue(t *testing.T) {
	h, f := fakeRingHandler(2)
	f.entered, f.resume = make(chan struct{}), make(chan struct{})
	q, _, status := ringTestQueue([]ringTestRequest{{blkTOut, 0, []byte("old")}}, virtq.Config{})
	notify := make(chan struct{}, 1)
	notify <- struct{}{}
	if err := h.QueueReady(0, q, notify); err != nil {
		t.Fatal(err)
	}
	<-f.entered
	close(notify)
	reset := make(chan error, 1)
	go func() { reset <- h.ResetQueues() }()
	select {
	case <-reset:
		t.Fatal("reset did not drain outstanding I/O")
	case <-time.After(10 * time.Millisecond):
	}
	close(f.resume)
	select {
	case err := <-reset:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("reset did not join retired owner")
	}
	if status[0][0] != blkSOK || f.closed != 0 || h.ring != f {
		t.Fatal("reset lost completion or closed reusable backend")
	}
	f.entered, f.resume = nil, nil
	q, _, status = ringTestQueue([]ringTestRequest{{blkTOut, 1, []byte("new")}}, virtq.Config{})
	notify = make(chan struct{}, 1)
	notify <- struct{}{}
	close(notify)
	if err := h.QueueReady(0, q, notify); err != nil {
		t.Fatal("queue could not restart:", err)
	}
	if err := h.ResetQueues(); err != nil {
		t.Fatal(err)
	}
	if status[0][0] != blkSOK || string(f.storage.buf[512:515]) != "new" {
		t.Fatal("reinitialized queue failed")
	}
	if err := h.Close(); err != nil || f.closed != 1 {
		t.Fatal("close after reset failed")
	}
}

func TestBlockRingConfigurationAndStorageFallback(t *testing.T) {
	for _, depth := range []int{-1, 257} {
		if _, err := (BlockDevice{Storage: &MemStorage{}, IOUring: true, IOUringQueueDepth: depth}).NewHandler(); err == nil {
			t.Fatalf("accepted depth %d", depth)
		}
	}
	for _, depth := range []int{0, 1, 256} {
		handler, err := (BlockDevice{Storage: &MemStorage{}, IOUring: true, IOUringQueueDepth: depth}).NewHandler()
		if err != nil {
			t.Fatal(err)
		}
		h := handler.(*blockHandler)
		if h.ring != nil || depth == 0 && h.cfg.IOUringQueueDepth != 32 {
			t.Fatal("non-file fallback/default depth incorrect")
		}
		_ = h.Close()
	}
}

func TestBlockRingTransientErrorsFallBackSynchronously(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EINTR, syscall.EAGAIN, syscall.EBUSY} {
		t.Run(errno.Error(), func(t *testing.T) {
			h, f := fakeRingHandler(2)
			h.cfg.Metrics = NewBlockMetrics("test", 2<<20, false)
			f.result = func(int, blockRingOp) int32 { return -int32(errno) }
			q, _, statuses := ringTestQueue([]ringTestRequest{{blkTOut, 0, []byte("safe")}}, virtq.Config{})
			if err := h.handle(q); err != nil {
				t.Fatal(err)
			}
			if stats := h.cfg.Metrics.Snapshot(); statuses[0][0] != blkSOK ||
				string(f.storage.buf[:4]) != "safe" || stats.WriteBytes != 4 ||
				stats.CompletedOps != 1 || stats.Errors != 0 || stats.InFlight != 0 {
				t.Fatalf("fallback failed: status=%d stats=%+v", statuses[0][0], stats)
			}
		})
	}
}
