//go:build linux && (amd64 || arm64)

package virtio

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"unsafe"

	"kube-vm/virtio/virtq"
)

func ringTestFile(t testing.TB, size int64) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "block-ring-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = file.Close()
	})
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestBlockRingLinuxUAPILayout(t *testing.T) {
	if unsafe.Sizeof(ringParams{}) != 120 || unsafe.Sizeof(ringSQE{}) != 64 ||
		unsafe.Sizeof(ringCQE{}) != 16 || unsafe.Offsetof(ringParams{}.sq) != 40 ||
		unsafe.Offsetof(ringParams{}.cq) != 80 || unsafe.Offsetof(ringOffsets{}.array) != 24 ||
		unsafe.Offsetof(ringCQOffsets{}.cqes) != 20 {
		t.Fatal("io_uring UAPI layout mismatch")
	}
}

func TestBlockRingLinuxFileIO(t *testing.T) {
	file := ringTestFile(t, 32*4096)
	ring, err := newBlockRing(file, 32)
	if err != nil {
		t.Skipf("kernel io_uring unavailable/restricted: %v", err)
	}
	defer ring.Close()
	ops := make([]blockRingOp, 32)
	for i := range ops {
		ops[i] = blockRingOp{op: blkTOut, offset: int64(i * 4096), data: bytes.Repeat([]byte{byte(i + 1)}, 4096)}
	}
	for i, result := range ring.Execute(ops) {
		if result != 4096 {
			t.Fatalf("write %d: %d", i, result)
		}
	}
	if result := ring.Execute([]blockRingOp{{op: blkTFlush}})[0]; result != 0 {
		t.Fatalf("fsync: %d", result)
	}
	for i := range ops {
		ops[i].op = blkTIn
		clear(ops[i].data)
	}
	for i, result := range ring.Execute(ops) {
		if result != 4096 || !bytes.Equal(ops[i].data, bytes.Repeat([]byte{byte(i + 1)}, 4096)) {
			t.Fatalf("read %d: result=%d data mismatch", i, result)
		}
	}
}

func TestBlockRingLinuxCreationFallbackAndReadOnly(t *testing.T) {
	file := ringTestFile(t, 4096)
	for _, readOnly := range []bool{false, true} {
		handler, err := (BlockDevice{Storage: &FileStorage{File: file}, IOUring: true, ReadOnly: readOnly}).NewHandler()
		if err != nil {
			t.Fatal("ring setup restrictions must not fail device creation:", err)
		}
		if readOnly && handler.GetFeatures()&blkFRO == 0 {
			t.Fatal("ring changed read-only feature")
		}
		if err := handler.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBlockRingLinuxShortRead(t *testing.T) {
	file := ringTestFile(t, 4096)
	if _, err := file.WriteAt([]byte("ab"), 0); err != nil {
		t.Fatal(err)
	}
	ring, err := newBlockRing(file, 2)
	if err != nil {
		t.Skipf("kernel io_uring unavailable/restricted: %v", err)
	}
	defer ring.Close()
	if err := file.Truncate(2); err != nil {
		t.Fatal(err)
	}
	ops := []blockRingOp{{op: blkTIn, data: make([]byte, 4)}, {op: blkTIn, offset: 512, data: make([]byte, 4)}}
	results := ring.Execute(ops)
	if results[0] != 2 || results[1] != 0 || string(ops[0].data[:2]) != "ab" {
		t.Fatalf("short reads: %v, data=%q", results, ops[0].data)
	}
}

func TestBlockRingLinuxDepthAndWrap(t *testing.T) {
	for _, depth := range []int{1, 3, 256} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			file := ringTestFile(t, int64(depth*512))
			ring, err := newBlockRing(file, depth)
			if err != nil {
				t.Skipf("kernel io_uring unavailable/restricted: %v", err)
			}
			defer ring.Close()
			ops := make([]blockRingOp, depth)
			for i := range ops {
				ops[i] = blockRingOp{op: blkTOut, offset: int64(i * 512), data: bytes.Repeat([]byte{byte(i)}, 512)}
			}
			for range 5 {
				for i, result := range ring.Execute(ops) {
					if result != 512 {
						t.Fatalf("operation %d: result=%d", i, result)
					}
				}
			}
		})
	}
}

func TestBlockRingLinuxVirtqueue(t *testing.T) {
	file := ringTestFile(t, 64<<10)
	metrics := NewBlockMetrics("file", 64<<10, false)
	handler, err := (BlockDevice{Storage: &FileStorage{File: file}, IOUring: true, IOUringQueueDepth: 4, Metrics: metrics}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()
	h := handler.(*blockHandler)
	if h.ring == nil {
		t.Skip("kernel io_uring unavailable/restricted")
	}
	var requests []ringTestRequest
	for i := 0; i < 5; i++ {
		requests = append(requests, ringTestRequest{blkTOut, uint64(i * 8), bytes.Repeat([]byte{byte(i + 1)}, 4096)})
	}
	requests = append(requests, ringTestRequest{blkTFlush, 0, nil})
	for i := 0; i < 5; i++ {
		requests = append(requests, ringTestRequest{blkTIn, uint64(i * 8), make([]byte, 4096)})
	}
	q, _, statuses := ringTestQueue(requests, virtq.Config{})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	for i, status := range statuses {
		if status[0] != blkSOK {
			t.Fatalf("request %d status=%d", i, status[0])
		}
	}
	for i := 0; i < 5; i++ {
		if !bytes.Equal(requests[i].data, requests[i+6].data) {
			t.Fatalf("read %d mismatch", i)
		}
	}
	if stats := metrics.Snapshot(); stats.ReadBytes != 5*4096 || stats.WriteBytes != 5*4096 ||
		stats.CompletedOps != 11 || stats.InFlight != 0 || stats.Errors != 0 {
		t.Fatalf("metrics=%+v", stats)
	}
}

func TestBlockRingLinuxAppendFileFallsBack(t *testing.T) {
	file := ringTestFile(t, 4096)
	appendFile, err := os.OpenFile(file.Name(), os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer appendFile.Close()
	handler, err := (BlockDevice{Storage: &FileStorage{File: appendFile}, IOUring: true}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()
	if handler.(*blockHandler).ring != nil {
		t.Fatal("io_uring must not bypass os.File.WriteAt append rejection")
	}
}

// Compare cached-read backend costs across request sizes and queue depths. The
// worker baseline uses four persistent workers, not one goroutine per operation.
// End-to-end VM performance additionally includes descriptor parsing and copies.
func BenchmarkBlockFileBackends(b *testing.B) {
	for _, depth := range []int{1, 8, 32} {
		for _, size := range []int{4 << 10, 128 << 10} {
			b.Run(fmt.Sprintf("depth%d/bytes%d", depth, size), func(b *testing.B) {
				benchmarkBlockFileBackends(b, depth, size)
			})
		}
	}
}

func benchmarkBlockFileBackends(b *testing.B, depth, size int) {
	file := ringTestFile(b, int64(depth*size))
	if _, err := file.WriteAt(make([]byte, depth*size), 0); err != nil {
		b.Fatal(err)
	}
	storage := &FileStorage{File: file}
	ops := make([]blockRingOp, depth)
	for i := range ops {
		ops[i] = blockRingOp{op: blkTIn, offset: int64(i * size), data: make([]byte, size)}
	}
	b.Run("sync", func(b *testing.B) {
		b.SetBytes(int64(depth * size))
		b.ReportAllocs()
		for b.Loop() {
			for _, op := range ops {
				if _, err := storage.ReadAt(op.data, op.offset); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("workers4", func(b *testing.B) {
		jobs := make(chan blockRingOp, depth)
		results := make(chan error, depth)
		var workers sync.WaitGroup
		for range 4 {
			workers.Go(func() {
				for op := range jobs {
					_, err := storage.ReadAt(op.data, op.offset)
					results <- err
				}
			})
		}
		defer func() { close(jobs); workers.Wait() }()
		b.SetBytes(int64(depth * size))
		b.ReportAllocs()
		for b.Loop() {
			for _, op := range ops {
				jobs <- op
			}
			for range ops {
				if err := <-results; err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("io_uring", func(b *testing.B) {
		ring, err := newBlockRing(file, depth)
		if err != nil {
			b.Skipf("kernel io_uring unavailable/restricted: %v", err)
		}
		defer ring.Close()
		b.SetBytes(int64(depth * size))
		b.ReportAllocs()
		for b.Loop() {
			for _, result := range ring.Execute(ops) {
				if result != int32(size) {
					b.Fatalf("read completion: %d", result)
				}
			}
		}
	})
}
