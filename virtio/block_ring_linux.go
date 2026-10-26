//go:build linux && (amd64 || arm64)

package virtio

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	ringOpFsync = 3
	ringOpRead  = 22
	ringOpWrite = 23
)

// These layouts are the stable Linux UAPI from linux/io_uring.h. This wrapper
// intentionally supports only ordinary 64-byte SQEs and 16-byte CQEs, without
// SQPOLL, registered files, registered buffers, or extended ring layouts.
type ringOffsets struct {
	head, tail, mask, entries, flags, dropped, array, reserved uint32
	user                                                       uint64
}

type ringCQOffsets struct {
	head, tail, mask, entries, overflow, cqes, flags, reserved uint32
	user                                                       uint64
}

type ringParams struct {
	sqEntries, cqEntries, flags, sqThreadCPU, sqThreadIdle, features, wqFD uint32
	reserved                                                               [3]uint32
	sq                                                                     ringOffsets
	cq                                                                     ringCQOffsets
}

type ringSQE struct {
	opcode, flags   uint8
	ioprio          uint16
	fd              int32
	offset, addr    uint64
	length, opFlags uint32
	user            uint64
	extra           [24]byte
}

type ringCQE struct {
	user   uint64
	result int32
	flags  uint32
}

type linuxBlockRing struct {
	fd, fileFD            int
	file                  *os.File // keep the file alive; ownership stays with FileStorage
	params                ringParams
	sq, cq, sqes, buffers []byte
	// Nil uses the syscall; tests can exercise rejected enter without a kernel ring.
	enterFunc func(submit, wait uint32) (uint32, unix.Errno)
}

func newBlockRing(file *os.File, depth int) (blockRing, error) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("io_uring requires a regular file")
	}
	flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_APPEND != 0 {
		// os.File.WriteAt rejects O_APPEND; raw ring writes would instead append.
		return nil, fmt.Errorf("io_uring requires a non-append file")
	}
	r := &linuxBlockRing{fd: -1, fileFD: int(file.Fd()), file: file}
	fd, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, uintptr(depth), uintptr(unsafe.Pointer(&r.params)), 0)
	if errno != 0 {
		return nil, errno
	}
	r.fd = int(fd)
	ok := false
	defer func() {
		if !ok {
			_ = r.Close()
		}
	}()
	// IORING_REGISTER_PROBE: last_op, ops_len, reserved, then probe_op[256].
	probe := make([]byte, 16+256*8)
	_, _, errno = unix.Syscall6(unix.SYS_IO_URING_REGISTER, fd, 8, uintptr(unsafe.Pointer(&probe[0])), 256, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	for _, op := range []byte{ringOpRead, ringOpWrite, ringOpFsync} {
		supported := false
		for i := 0; i < int(probe[1]); i++ {
			p := probe[16+i*8:]
			if p[0] == op && p[2]&1 != 0 {
				supported = true
			}
		}
		if !supported {
			return nil, fmt.Errorf("io_uring opcode %d unavailable", op)
		}
	}
	mapAt := func(length int, offset int64) ([]byte, error) {
		return unix.Mmap(r.fd, offset, length, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	}
	sqSize := int(r.params.sq.array) + int(r.params.sqEntries)*4
	cqSize := int(r.params.cq.cqes) + int(r.params.cqEntries)*16
	// IORING_FEAT_SINGLE_MMAP permits both rings in the SQ mapping.
	if r.params.features&1 != 0 {
		r.sq, err = mapAt(max(sqSize, cqSize), 0)
		r.cq = r.sq
	} else {
		r.sq, err = mapAt(sqSize, 0)
		if err == nil {
			r.cq, err = mapAt(cqSize, 0x8000000)
		}
	}
	if err != nil {
		return nil, err
	}
	r.sqes, err = mapAt(int(r.params.sqEntries)*64, 0x10000000)
	if err != nil {
		return nil, err
	}
	r.buffers, err = unix.Mmap(-1, 0, depth*blockRingMaxBytes, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return nil, err
	}
	ok = true
	return r, nil
}

func ringWord(mapping []byte, offset uint32) *uint32 {
	return (*uint32)(unsafe.Pointer(&mapping[offset]))
}

func (r *linuxBlockRing) enter(submit, wait uint32) (uint32, unix.Errno) {
	if r.enterFunc != nil {
		return r.enterFunc(submit, wait)
	}
	flags := uintptr(0)
	if wait != 0 {
		flags = 1 // IORING_ENTER_GETEVENTS
	}
	n, _, errno := unix.Syscall6(unix.SYS_IO_URING_ENTER, uintptr(r.fd), uintptr(submit), uintptr(wait), flags, 0, 0)
	return uint32(n), errno
}

func (r *linuxBlockRing) Execute(ops []blockRingOp) []int32 {
	results := make([]int32, len(ops))
	if len(ops) == 0 {
		return results
	}
	tail := atomic.LoadUint32(ringWord(r.sq, r.params.sq.tail))
	mask := atomic.LoadUint32(ringWord(r.sq, r.params.sq.mask))
	for i, op := range ops {
		index := (tail + uint32(i)) & mask
		sqe := (*ringSQE)(unsafe.Pointer(&r.sqes[int(index)*64]))
		*sqe = ringSQE{fd: int32(r.fileFD), offset: uint64(op.offset), user: uint64(i)}
		switch op.op {
		case blkTFlush:
			sqe.opcode = ringOpFsync
		case blkTIn, blkTOut:
			sqe.opcode = ringOpRead
			if op.op == blkTOut {
				sqe.opcode = ringOpWrite
			}
			buf := r.buffers[i*blockRingMaxBytes : (i+1)*blockRingMaxBytes]
			if op.op == blkTOut {
				copy(buf, op.data)
			}
			sqe.addr = uint64(uintptr(unsafe.Pointer(&buf[0])))
			sqe.length = uint32(len(op.data))
		}
		*ringWord(r.sq, r.params.sq.array+index*4) = index
	}
	atomic.StoreUint32(ringWord(r.sq, r.params.sq.tail), tail+uint32(len(ops)))
	accepted := uint32(0)
	for accepted < uint32(len(ops)) {
		previous := accepted
		_, errno := r.enter(uint32(len(ops))-accepted, 0)
		accepted = atomic.LoadUint32(ringWord(r.sq, r.params.sq.head)) - tail
		if errno == 0 && accepted == previous {
			errno = unix.EAGAIN
		}
		if errno != 0 {
			// The kernel may have consumed SQEs before reporting an error.
			// Withdraw only unconsumed entries and drain everything accepted.
			head := atomic.LoadUint32(ringWord(r.sq, r.params.sq.head))
			accepted = head - tail
			atomic.StoreUint32(ringWord(r.sq, r.params.sq.tail), head)
			for i := int(accepted); i < len(ops); i++ {
				results[i] = -int32(errno)
			}
			break
		}
	}
	completed := uint32(0)
	for completed < accepted {
		head := atomic.LoadUint32(ringWord(r.cq, r.params.cq.head))
		end := atomic.LoadUint32(ringWord(r.cq, r.params.cq.tail))
		mask := atomic.LoadUint32(ringWord(r.cq, r.params.cq.mask))
		for head != end {
			cqe := *(*ringCQE)(unsafe.Pointer(&r.cq[int(r.params.cq.cqes)+int(head&mask)*16]))
			results[cqe.user] = cqe.result
			head++
			completed++
		}
		atomic.StoreUint32(ringWord(r.cq, r.params.cq.head), head)
		if completed < accepted {
			_, errno := r.enter(0, 1)
			if errno != 0 {
				// Never release kernel-referenced buffers on a wait failure.
				// Back off even on EINTR/EAGAIN, but retry enter: task-work
				// completions may need to run in the submitting thread.
				time.Sleep(time.Millisecond)
			}
		}
	}
	for i, op := range ops {
		if op.op == blkTIn && results[i] > 0 {
			copy(op.data, r.buffers[i*blockRingMaxBytes:i*blockRingMaxBytes+int(results[i])])
		}
	}
	return results
}

func (r *linuxBlockRing) Close() error {
	// Execute has drained all accepted operations before any mapping is freed.
	if r.sq != nil && r.cq != nil && &r.sq[0] == &r.cq[0] {
		r.cq = nil
	}
	var closeErr error
	for _, mapping := range [][]byte{r.buffers, r.sqes, r.cq, r.sq} {
		if mapping != nil {
			if err := unix.Munmap(mapping); err != nil {
				closeErr = err
			}
		}
	}
	r.buffers, r.sqes, r.cq, r.sq = nil, nil, nil, nil
	if r.fd >= 0 {
		if err := unix.Close(r.fd); err != nil {
			closeErr = err
		}
		r.fd = -1
	}
	return closeErr
}
