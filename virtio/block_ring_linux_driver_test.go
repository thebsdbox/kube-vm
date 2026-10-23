//go:build linux && (amd64 || arm64)

package virtio

import (
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func testMappedBlockRing(t *testing.T) *linuxBlockRing {
	t.Helper()
	r := &linuxBlockRing{fd: -1, params: ringParams{
		sqEntries: 2, cqEntries: 4,
		sq: ringOffsets{head: 0, tail: 4, mask: 8, array: 64},
		cq: ringCQOffsets{head: 0, tail: 4, mask: 8, cqes: 64},
	}}
	t.Cleanup(func() { _ = r.Close() })
	mapping := func(length int) []byte {
		t.Helper()
		p, err := unix.Mmap(-1, 0, length, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	r.sq = mapping(128)
	r.cq = mapping(128)
	r.sqes = mapping(128)
	r.buffers = mapping(2 * blockRingMaxBytes)
	*ringWord(r.sq, r.params.sq.mask) = 1
	*ringWord(r.cq, r.params.cq.mask) = 3
	return r
}

func TestBlockRingSubmitWithoutProgressDoesNotSpin(t *testing.T) {
	r := testMappedBlockRing(t)
	calls := 0
	r.enterFunc = func(uint32, uint32) (uint32, unix.Errno) {
		calls++
		return 0, 0
	}
	results := r.Execute([]blockRingOp{{op: blkTFlush}})
	if calls != 1 || results[0] != -int32(unix.EAGAIN) {
		t.Fatalf("calls=%d results=%v", calls, results)
	}
}

func TestBlockRingWaitEnterErrorsDrainWithoutRetrySpin(t *testing.T) {
	for _, errno := range []unix.Errno{unix.EINTR, unix.EAGAIN, unix.EPERM} {
		t.Run(errno.Error(), func(t *testing.T) {
			r := testMappedBlockRing(t)
			waitEntered, done := make(chan struct{}), make(chan struct{})
			var waits atomic.Int32
			var waitTimes []time.Time
			r.enterFunc = func(submit, wait uint32) (uint32, unix.Errno) {
				if submit != 0 {
					atomic.StoreUint32(ringWord(r.sq, r.params.sq.head), submit)
					return submit, 0
				}
				if wait != 0 {
					waitTimes = append(waitTimes, time.Now())
					if waits.Add(1) == 1 {
						close(waitEntered)
					}
				}
				return 0, errno
			}
			go func() {
				<-waitEntered
				time.Sleep(5 * time.Millisecond)
				copy(r.buffers, "abcd")
				copy(r.buffers[blockRingMaxBytes:], "wxyz")
				*(*ringCQE)(unsafe.Pointer(&r.cq[64])) = ringCQE{user: 1, result: 2}
				*(*ringCQE)(unsafe.Pointer(&r.cq[80])) = ringCQE{user: 0, result: 4}
				atomic.StoreUint32(ringWord(r.cq, r.params.cq.tail), 2)
				close(done)
			}()
			ops := []blockRingOp{{op: blkTIn, data: make([]byte, 4)}, {op: blkTIn, offset: 512, data: make([]byte, 4)}}
			results := r.Execute(ops)
			<-done
			if waits.Load() < 1 || results[0] != 4 || results[1] != 2 ||
				string(ops[0].data) != "abcd" || string(ops[1].data) != "wx\x00\x00" {
				t.Fatalf("wait calls=%d results=%v data=%q/%q", waits.Load(), results, ops[0].data, ops[1].data)
			}
			for i := 1; i < len(waitTimes); i++ {
				if waitTimes[i].Sub(waitTimes[i-1]) < 500*time.Microsecond {
					t.Fatal("rejected wait-enter calls retried without backoff")
				}
			}
			if atomic.LoadUint32(ringWord(r.cq, r.params.cq.head)) != 2 {
				t.Fatal("Execute returned before draining accepted completions")
			}
		})
	}
}

func TestBlockRingSubmitErrorsWithdrawOnlyUnaccepted(t *testing.T) {
	for _, accepted := range []uint32{0, 1} {
		t.Run(string(rune('0'+accepted)), func(t *testing.T) {
			r := testMappedBlockRing(t)
			r.enterFunc = func(submit, _ uint32) (uint32, unix.Errno) {
				atomic.StoreUint32(ringWord(r.sq, r.params.sq.head), accepted)
				if accepted != 0 {
					copy(r.buffers, "done")
					*(*ringCQE)(unsafe.Pointer(&r.cq[64])) = ringCQE{user: 0, result: 4}
					atomic.StoreUint32(ringWord(r.cq, r.params.cq.tail), accepted)
				}
				return 0, unix.EINTR
			}
			results := r.Execute([]blockRingOp{{op: blkTIn, data: make([]byte, 4)}, {op: blkTIn, data: make([]byte, 4)}})
			if results[1] != -int32(unix.EINTR) ||
				accepted == 0 && results[0] != -int32(unix.EINTR) ||
				accepted == 1 && results[0] != 4 {
				t.Fatalf("accepted=%d results=%v", accepted, results)
			}
			if atomic.LoadUint32(ringWord(r.sq, r.params.sq.tail)) != accepted ||
				atomic.LoadUint32(ringWord(r.cq, r.params.cq.head)) != accepted {
				t.Fatal("submission error left accepted work or unconsumed SQEs outstanding")
			}
		})
	}
}
