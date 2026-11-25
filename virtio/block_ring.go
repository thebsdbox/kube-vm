package virtio

import (
	"encoding/binary"
	"errors"
	"log/slog"
	"syscall"
	"time"

	"kube-vm/virtio/virtq"
)

// Each request uses at most 128 KiB of host-owned transfer memory. Larger
// requests retain the synchronous path; depth bounds total staging memory.
const blockRingMaxBytes = 128 << 10

type blockRingOp struct {
	op     uint32
	offset int64
	data   []byte
}

// Execute returns results indexed by submission order, regardless of CQE order.
// It MUST drain every submitted operation before returning, including on error.
// Close is only called by the queue owner, with no operations outstanding.
type blockRing interface {
	Execute([]blockRingOp) []int32
	Close() error
}

type ringRequest struct {
	chain   *virtq.Chain
	status  []byte
	buffers [][]byte
	io      blockRingOp
	started time.Time
}

// prepareRing deliberately leaves unsupported, malformed and oversized requests
// to the existing synchronous validator. No metrics or guest bytes change here.
func (h *blockHandler) prepareRing(c *virtq.Chain) *ringRequest {
	if len(c.Desc) > 256 {
		return nil
	}
	c.Desc = append([]virtq.Desc(nil), c.Desc...)
	last := len(c.Desc) - 1
	if last < 1 || !c.Desc[0].IsRO() || !c.Desc[last].IsWO() {
		return nil
	}
	hdr, err := c.Buf(0)
	if err != nil || len(hdr) != 16 {
		return nil
	}
	status, err := c.Buf(last)
	if err != nil || len(status) != 1 {
		return nil
	}
	r := &ringRequest{chain: c, status: status}
	r.io.op = binary.LittleEndian.Uint32(hdr)
	if r.io.op == blkTFlush {
		if h.w == nil || h.s == nil {
			return nil
		}
		return r
	}
	if r.io.op != blkTIn && r.io.op != blkTOut || r.io.op == blkTOut && h.w == nil {
		return nil
	}
	sector := binary.LittleEndian.Uint64(hdr[8:])
	if sector > uint64((1<<63-1)/512) {
		return nil
	}
	r.io.offset = int64(sector * 512)
	size, err := h.cfg.Storage.Size()
	if err != nil {
		return nil
	}
	total := 0
	for i := 1; i < last; i++ {
		d := c.Desc[i]
		if d.IsWO() != (r.io.op == blkTIn) || uint64(total)+uint64(d.Len) > blockRingMaxBytes {
			return nil
		}
		total += int(d.Len)
	}
	if r.io.offset > size || int64(total) > size-r.io.offset || total == 0 {
		return nil
	}
	for i := 1; i < last; i++ {
		b, err := c.Buf(i)
		if err != nil {
			return nil
		}
		r.buffers = append(r.buffers, b)
	}
	r.io.data = make([]byte, total)
	return r
}

func ringConflict(a, b *ringRequest) bool {
	if a.io.op == blkTFlush || b.io.op == blkTFlush {
		return true
	}
	if a.io.offset < b.io.offset+int64(len(b.io.data)) && b.io.offset < a.io.offset+int64(len(a.io.data)) {
		return true
	}
	// Guest buffers and indirect tables may alias. Preserve table ranges even
	// after prepareRing replaces the table's live view with copied descriptors.
	for _, x := range a.chain.Desc {
		for _, y := range b.chain.Desc {
			if descriptorOverlap(x, y) {
				return true
			}
		}
	}
	at, aIndirect := a.chain.IndirectTable()
	bt, bIndirect := b.chain.IndirectTable()
	if aIndirect {
		for _, y := range b.chain.Desc {
			if descriptorOverlap(at, y) {
				return true
			}
		}
	}
	if bIndirect {
		for _, x := range a.chain.Desc {
			if descriptorOverlap(x, bt) {
				return true
			}
		}
	}
	if aIndirect && bIndirect && descriptorOverlap(at, bt) {
		return true
	}
	return false
}

func descriptorOverlap(x, y virtq.Desc) bool {
	return x.Len != 0 && y.Len != 0 && (x.Addr <= y.Addr && y.Addr-x.Addr < uint64(x.Len) ||
		y.Addr < x.Addr && x.Addr-y.Addr < uint64(y.Len))
}

// A finite batch lives entirely inside one WithAccess call. Snapshot writers
// wait for host I/O and completion publication, never for new guest input.
// Shutdown drains accepted file I/O rather than cancelling it. As with ordinary
// file ReadAt/Sync, an unresponsive backing filesystem can delay shutdown.
func (h *blockHandler) drainRing(q *virtq.Queue) (bool, error) {
	batch := make([]*ringRequest, 0, h.cfg.IOUringQueueDepth)
	flush := func() error {
		err := h.executeRing(batch)
		batch = batch[:0]
		return err
	}
	for i := 0; i < h.cfg.IOUringQueueDepth; i++ {
		c, err := q.Next()
		if err != nil || c == nil {
			return false, errors.Join(flush(), err)
		}
		r := h.prepareRing(c)
		conflict := r == nil
		if r != nil {
			for _, prev := range batch {
				conflict = conflict || ringConflict(prev, r)
			}
		}
		if conflict {
			batchErr := flush()
			if err := c.RefreshDescriptors(); err != nil {
				return false, errors.Join(batchErr, err)
			}
			if batchErr != nil {
				// The chain was already consumed; still publish its completion.
				return false, errors.Join(batchErr, h.handleRequest(c))
			}
			// Re-read both table entries and payloads after aliased older I/O.
			r = h.prepareRing(c)
		}
		if r == nil {
			if err := h.handleRequest(c); err != nil {
				return false, err
			}
			continue
		}
		if r.io.op == blkTOut {
			r.status[0] = blkSOK
			offset := 0
			for _, b := range r.buffers {
				offset += copy(r.io.data[offset:], b)
			}
		}
		r.started = h.cfg.Metrics.begin(r.io.op)
		batch = append(batch, r)
	}
	return true, flush()
}

func (h *blockHandler) executeRing(batch []*ringRequest) error {
	if len(batch) == 0 {
		return nil
	}
	ops := make([]blockRingOp, len(batch))
	for i, r := range batch {
		ops[i] = r.io
	}
	results := h.ring.Execute(ops)
	var releaseErr error
	for i, r := range batch {
		result := results[i]
		ioFailed := false
		// An opcode may be supported by the ring but rejected by a particular
		// filesystem or security policy. Such negative results transfer no bytes.
		if result == -int32(syscall.EOPNOTSUPP) || result == -int32(syscall.ENOSYS) ||
			result == -int32(syscall.EPERM) || result == -int32(syscall.EACCES) || result == -int32(syscall.EINVAL) ||
			result == -int32(syscall.EAGAIN) || result == -int32(syscall.EBUSY) || result == -int32(syscall.EINTR) {
			var n int
			var err error
			switch r.io.op {
			case blkTIn:
				n, err = h.r.ReadAt(r.io.data, r.io.offset)
			case blkTOut:
				n, err = h.w.WriteAt(r.io.data, r.io.offset)
			case blkTFlush:
				err = h.s.Sync()
			}
			result = int32(n)
			ioFailed = err != nil
		}
		used := 1
		var readBytes, writeBytes uint64
		r.status[0] = blkSOK
		if result < 0 {
			r.status[0] = blkSIOErr
		} else {
			n := min(int(result), len(r.io.data))
			if r.io.op == blkTIn {
				readBytes = uint64(n)
				used += n
				offset := 0
				for _, b := range r.buffers {
					offset += copy(b, r.io.data[offset:n])
					if offset == n {
						break
					}
				}
			} else if r.io.op == blkTOut {
				writeBytes = uint64(n)
			}
			if int(result) != len(r.io.data) || ioFailed {
				r.status[0] = blkSIOErr
			}
		}
		failed := r.status[0] != blkSOK
		if failed {
			slog.Error("virtio-blk io_uring I/O failed", "op", r.io.op, "result", result)
		}
		releaseErr = errors.Join(releaseErr, r.chain.Release(used))
		h.cfg.Metrics.finish(r.started, readBytes, writeBytes, failed)
	}
	return releaseErr
}
