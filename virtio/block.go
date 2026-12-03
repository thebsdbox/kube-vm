package virtio

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"

	"kube-vm/virtio/virtq"
)

// BlockDevice configures a virtio block device.
type BlockDevice struct {

	// ReadOnly forces the device to be read-only.
	ReadOnly bool

	// Storage is the backing storage for the device. Storage may also
	// implement the io.WriterAt interface to enable writes.
	Storage BlockStorage

	// Metrics optionally collects guest request statistics.
	Metrics *BlockMetrics

	// IOUring opts file-backed storage into Linux io_uring, when available.
	IOUring bool
	// IOUringQueueDepth bounds outstanding requests (default 32, maximum 256).
	IOUringQueueDepth int

	// SnapshotFeatures preserves the guest-visible feature contract when a
	// checkpoint changes the host storage implementation (for example RAM to file).
	SnapshotFeatures *uint64

	// ConfigChange, when set, is connected to the transport so the host can
	// announce a capacity change after growing Storage.
	ConfigChange *BlockConfigChange
}

// BlockConfigChange signals a virtio configuration change for one block
// device. It is shared between the device configuration and its handler.
type BlockConfigChange struct {
	mu     sync.Mutex
	notify func() error
}

// Attached reports whether a virtio transport can deliver notifications.
func (c *BlockConfigChange) Attached() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notify != nil
}

// Notify asks the guest to re-read the device configuration (capacity).
func (c *BlockConfigChange) Notify() error {
	c.mu.Lock()
	notify := c.notify
	c.mu.Unlock()
	if notify == nil {
		return fmt.Errorf("block device is not attached to a virtio transport")
	}
	return notify()
}

// BlockStorage is the basic interface to a block device's backing storage. It is
// read-only: To enable writes, storage types should also implement io.WriterAt.
type BlockStorage interface {
	io.ReaderAt

	// Size returns the storage size in bytes.
	Size() (int64, error)
}

// MemStorage is read-write block storage backed by a byte slice.
type MemStorage struct {
	Bytes []byte
}

// FileStorage is read-write block storage backed by a file.
type FileStorage struct {
	File *os.File
}

// HTTP storage is read-only block storage backed by an HTTP URL.
// The server must support HEAD requests and GET requests with a Range header.
type HTTPStorage struct {
	URL string

	// Client is the HTTP client to use for requests.
	// If nil, http.DefaultClient is used.
	Client *http.Client
}

type blockHandler struct {
	cfg             BlockDevice
	r               io.ReaderAt
	w               io.WriterAt
	s               interface{ Sync() error }
	wg              sync.WaitGroup
	ring            blockRing
	ioMu            sync.Mutex
	lifecycleMu     sync.Mutex
	stop            chan struct{}
	closed, started bool
}

// blkConfig has the same fields as struct virtio_blk_config.
type blkConfig struct {
	// 	le64 capacity;
	Capacity uint64 // expressed in 512-byte sectors
	// 	le32 size_max;
	SizeMax uint32
	// 	le32 seg_max;
	SegMax uint32
	// 	struct virtio_blk_geometry {
	// 			le16 cylinders;
	// 			u8 heads;
	// 			u8 sectors;
	// 	} geometry;
	Geometry struct {
		Cylinders uint16
		Heads     uint8
		Sectors   uint8
	}
	// 	le32 blk_size;
	BlkSize uint32
	// 	struct virtio_blk_topology {
	// 			// # of logical blocks per physical block (log2)
	// 			u8 physical_block_exp;
	// 			// offset of first aligned logical block
	// 			u8 alignment_offset;
	// 			// suggested minimum I/O size in blocks
	// 			le16 min_io_size;
	// 			// optimal (suggested maximum) I/O size in blocks
	// 			le32 opt_io_size;
	// 	} topology;
	Topology struct {
		PhysicalBlockExp uint8
		AlignmentOffset  uint8
		MinIOSize        uint16
		OptIOSize        uint32
	}
	// 	u8 writeback;
	Writeback uint8
	// u8 unused0;
	_ byte
	// u16 num_queues;
	NumQueues uint16
	// 	le32 max_discard_sectors;
	MaxDiscardSectors uint32
	// 	le32 max_discard_seg;
	MaxDiscardSeg uint32
	// 	le32 discard_sector_alignment;
	DiscardSectorAlignment uint32
	// 	le32 max_write_zeroes_sectors;
	MaxWriteZeroesSectors uint32
	// 	le32 max_write_zeroes_seg;
	MaxWriteZeroesSeg uint32
	// 	u8 write_zeroes_may_unmap;
	WriteZeroesMayUnmap uint8
	// 	u8 unused1[3];
	_ [3]byte
	// le32 max_secure_erase_sectors;
	MaxSecureEraseSectors uint32
	// le32 max_secure_erase_seg;
	MaxSecureEraseSeg uint32
	// le32 secure_erase_sector_alignment;
	SecureEraseSectorAlignment uint32
	// };
}

// features

const (
	blkFSizeMax     = 1 << 0  // max size of any single segment is in size_max
	blkFSegMac      = 1 << 1  // max number of segments in a request is in seg_max
	blkFGeometry    = 1 << 3  // disk-style geometry specified in geometry
	blkFRO          = 1 << 4  // device is read-only
	blkFBlkSize     = 1 << 5  // block size of disk is in blk_size
	blkFFlush       = 1 << 8  // cache flush command support
	blkFTopology    = 1 << 9  // device exports information on optimal I/O alignment
	blkFConfigWCE   = 1 << 10 // device can toggle its cache between writeback and writethrough modes
	blkFMQ          = 1 << 11 // device supports multiqueue
	blkFDiscard     = 1 << 12 // max discard sectors size in max_discard_sectors and max discard segment number in max_discard_seg
	blkFWriteZeroes = 1 << 13 // max write zeroes sectors size in max_write_zeroes_sectors and max write zeroes segment number in max_write_zeroes_seg
	blkFLifetime    = 1 << 14 // device supports providing storage lifetime information
	blkFSecureErase = 1 << 15 // device supports secure erase command, maximum erase sectors count in max_secure_erase_sectors and maximum erase segment number in max_secure_erase_seg
)

// op type

const (
	blkTIn          = 0
	blkTOut         = 1
	blkTFlush       = 4
	blkTGetID       = 8
	blkTGetLifetime = 10
	blkTDiscard     = 11
	blkTWriteZeroes = 13
	blkTSecureErase = 14
)

// op status

const (
	blkSOK     = 0
	blkSIOErr  = 1
	blkSUnsupp = 2
)

func (cfg BlockDevice) NewHandler() (DeviceHandler, error) {
	if cfg.IOUring {
		if cfg.IOUringQueueDepth == 0 {
			cfg.IOUringQueueDepth = 32
		}
		if cfg.IOUringQueueDepth < 1 || cfg.IOUringQueueDepth > 256 {
			return nil, fmt.Errorf("io_uring queue depth must be between 1 and 256")
		}
	}
	h := &blockHandler{cfg: cfg, r: cfg.Storage, stop: make(chan struct{})}

	if !cfg.ReadOnly {
		h.w, _ = cfg.Storage.(io.WriterAt)
		h.s, _ = cfg.Storage.(interface{ Sync() error })
	}
	if cfg.IOUring {
		if storage, ok := cfg.Storage.(*FileStorage); ok && storage.File != nil {
			// COW, HTTP and custom storage must retain their interface semantics.
			var err error
			h.ring, err = newBlockRing(storage.File, cfg.IOUringQueueDepth)
			if err != nil {
				slog.Warn("io_uring unavailable; using synchronous block I/O", "error", err)
			}
		}
	}

	return h, nil
}

func (h *blockHandler) GetType() DeviceID {
	return BlockDeviceID
}

func (h *blockHandler) GetFeatures() (features uint64) {
	if h.cfg.SnapshotFeatures != nil {
		return *h.cfg.SnapshotFeatures
	}
	if h.w == nil {
		return blkFRO
	}
	if h.s != nil {
		features |= blkFFlush
	}

	return
}

func (h *blockHandler) Ready(negotiatedFeatures uint64) error {
	if h.w == nil && negotiatedFeatures&blkFRO == 0 {
		panic("block device is read-only")
	}

	return nil
}

func (h *blockHandler) QueueReady(num int, q *virtq.Queue, notify <-chan struct{}) error {
	if num == 0 {
		h.lifecycleMu.Lock()
		defer h.lifecycleMu.Unlock()
		if h.closed || h.started {
			return fmt.Errorf("block queue already started or closed")
		}
		h.started = true
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			for {
				select {
				case <-h.stop:
					return
				case _, ok := <-notify:
					if !ok {
						return
					}
				}
				if err := h.handle(q); err != nil {
					slog.Error("virtio-blk request handling failed", "error", err)
				}
			}
		}()
	}

	return nil
}

func (h *blockHandler) handle(q *virtq.Queue) error {
	h.ioMu.Lock()
	defer h.ioMu.Unlock()
	if h.ring != nil {
		for {
			select {
			case <-h.stop:
				return nil
			default:
			}
			var more bool
			err := q.WithAccess(func() (err error) {
				more, err = h.drainRing(q)
				return err
			})
			if err != nil || !more {
				return err
			}
		}
	}
	return q.WithAccess(func() error { return h.drain(q) })
}

func (h *blockHandler) SetConfigNotifier(notify func() error) {
	if c := h.cfg.ConfigChange; c != nil {
		c.mu.Lock()
		c.notify = notify
		c.mu.Unlock()
	}
}

// SnapshotBlockStorage exposes logical bytes, not a COW overlay file.
func (h *blockHandler) SnapshotBlockStorage() (BlockStorage, bool) {
	return h.cfg.Storage, h.w == nil
}

func (h *blockHandler) drain(q *virtq.Queue) error {
	for {
		c, err := q.Next()
		if err != nil {
			return err
		}

		if c == nil {
			return nil
		}

		if err := h.handleRequest(c); err != nil {
			return err
		}
	}
}

func (h *blockHandler) handleRequest(c *virtq.Chain) error {
	if len(c.Desc) < 2 {
		return fmt.Errorf("block request needs header and status descriptors")
	}
	last := len(c.Desc) - 1
	if !c.Desc[last].IsWO() {
		return fmt.Errorf("block status descriptor is not write-only")
	}
	status, err := c.Buf(last)
	if err != nil {
		return err
	}
	if len(status) != 1 {
		return fmt.Errorf("invalid block status buffer length %d", len(status))
	}
	status[0] = blkSOK
	usedLen := 1
	var readBytes, writeBytes uint64
	op := ^uint32(0)
	if hdr, err := c.Buf(0); err == nil && len(hdr) == 16 {
		op = binary.LittleEndian.Uint32(hdr)
	}
	started := h.cfg.Metrics.begin(op)
	failed := false
	defer func() {
		h.cfg.Metrics.finish(started, readBytes, writeBytes, failed)
	}()
	// Even a malformed request with a usable status byte must be completed,
	// otherwise the guest can wait forever for a consumed descriptor.
	opErr := func() error {
		hdr, err := c.Buf(0)
		if err != nil {
			return err
		}
		if !c.Desc[0].IsRO() || len(hdr) != 16 {
			return fmt.Errorf("invalid block request header")
		}
		op := binary.LittleEndian.Uint32(hdr)
		sector := binary.LittleEndian.Uint64(hdr[8:])
		switch op {
		case blkTFlush:
			if h.w == nil || h.s == nil {
				status[0] = blkSUnsupp
				return nil
			}
			return h.s.Sync()
		case blkTIn, blkTOut:
			if op == blkTOut && h.w == nil {
				status[0] = blkSUnsupp
				return nil
			}
		default:
			status[0] = blkSUnsupp
			return nil
		}
		if sector > uint64((1<<63-1)/512) {
			return fmt.Errorf("block sector offset overflow: %d", sector)
		}
		offset := int64(sector * 512)
		// Validate the whole transfer before writing any of its segments.
		size, err := h.cfg.Storage.Size()
		if err != nil {
			return err
		}
		end := offset
		for i := 1; i < last; i++ {
			if c.Desc[i].IsWO() != (op == blkTIn) {
				return fmt.Errorf("invalid block data descriptor direction")
			}
			if end > size || int64(c.Desc[i].Len) > size-end {
				return fmt.Errorf("block request exceeds capacity")
			}
			end += int64(c.Desc[i].Len)
		}
		for i := 1; i < last; i++ {
			data, err := c.Buf(i)
			if err != nil {
				return err
			}
			var n int
			if op == blkTIn {
				n, err = h.cfg.Storage.ReadAt(data, offset)
				usedLen += n
				if n > 0 {
					readBytes += uint64(n)
				}
				if err == nil && n != len(data) {
					err = io.ErrUnexpectedEOF
				}
			} else {
				n, err = h.w.WriteAt(data, offset)
				if n > 0 {
					writeBytes += uint64(n)
				}
				if err == nil && n != len(data) {
					err = io.ErrShortWrite
				}
			}
			if err != nil {
				return err
			}
			offset += int64(n)
		}
		return nil
	}()
	if opErr != nil {
		status[0] = blkSIOErr
		slog.Error("virtio-blk I/O failed", "error", opErr)
	}
	// Do not read guest status after publishing completion: the guest may
	// immediately reuse that memory for another request.
	failed = status[0] != blkSOK
	return c.Release(usedLen)
}

func (h *blockHandler) ReadConfig(p []byte, off int) error {
	cfg, err := h.getBlkConfig()
	if err != nil {
		return err
	}

	buf := new(bytes.Buffer)
	if err := binary.Write(buf, binary.LittleEndian, cfg); err != nil {
		return err
	}

	raw := buf.Bytes()
	copy(p, raw[off:])

	return nil
}

func (h *blockHandler) Close() error {
	h.lifecycleMu.Lock()
	if !h.closed {
		h.closed = true
		if h.stop != nil {
			close(h.stop)
		}
	}
	h.lifecycleMu.Unlock()
	h.wg.Wait()
	h.ioMu.Lock()
	defer h.ioMu.Unlock()
	if h.ring != nil {
		err := h.ring.Close()
		h.ring = nil
		return err
	}
	return nil
}

// ResetQueues joins retired queue owners without closing the storage backend.
// The bus must first close their notification channels, invalidate access, and
// drain active I/O. It must release its gate before calling this method.
func (h *blockHandler) ResetQueues() error {
	h.lifecycleMu.Lock()
	defer h.lifecycleMu.Unlock()
	h.wg.Wait()
	if h.closed {
		return fmt.Errorf("block device is closed")
	}
	h.started = false
	return nil
}

func (h *blockHandler) getBlkConfig() (*blkConfig, error) {
	sz, err := h.cfg.Storage.Size()
	if err != nil {
		return nil, err
	}

	if sz%512 != 0 {
		panic("sz % 512 != 0")
	}

	cfg := blkConfig{
		Capacity: uint64(sz / 512),
	}

	return &cfg, nil
}

// ReadAt copies from the backing slice at off into p.
func (ms *MemStorage) ReadAt(p []byte, off int64) (n int, err error) {
	if off < 0 {
		return 0, fmt.Errorf("mem storage read negative offset %d", off)
	}
	if off > int64(len(ms.Bytes)) || off+int64(len(p)) > int64(len(ms.Bytes)) {
		return 0, io.EOF
	}
	return copy(p, ms.Bytes[off:off+int64(len(p))]), nil
}

// Size returns the size of the backing slice in bytes.
func (ms *MemStorage) Size() (int64, error) {
	return int64(len(ms.Bytes)), nil
}

// WriteAt copies p into the backing slice at off.
func (ms *MemStorage) WriteAt(p []byte, off int64) (n int, err error) {
	if off < 0 {
		return 0, fmt.Errorf("mem storage write negative offset %d", off)
	}
	if off > int64(len(ms.Bytes)) || off+int64(len(p)) > int64(len(ms.Bytes)) {
		return 0, io.ErrShortWrite
	}
	return copy(ms.Bytes[off:off+int64(len(p))], p), nil
}

// ReadAt reads from the backing file.
func (fs *FileStorage) ReadAt(p []byte, off int64) (n int, err error) {
	if off < 0 {
		return 0, fmt.Errorf("file storage read negative offset %d", off)
	}
	sz, err := fs.Size()
	if err != nil {
		return 0, err
	}
	if off > sz || off+int64(len(p)) > sz {
		return 0, io.EOF
	}
	return fs.File.ReadAt(p, off)
}

// Size stats the backing file and returns its size in bytes.
func (fs *FileStorage) Size() (int64, error) {
	info, err := fs.File.Stat()
	if err != nil {
		return 0, err
	}

	return info.Size(), nil
}

// WriteAt writes to the backing file.
func (fs *FileStorage) WriteAt(p []byte, off int64) (n int, err error) {
	if off < 0 {
		return 0, fmt.Errorf("file storage write negative offset %d", off)
	}
	sz, err := fs.Size()
	if err != nil {
		return 0, err
	}
	if off > sz || off+int64(len(p)) > sz {
		return 0, io.ErrShortWrite
	}
	return fs.File.WriteAt(p, off)
}

// Sync flushes pending writes to stable storage.
func (fs *FileStorage) Sync() error {
	return fs.File.Sync()
}

// ReadAt gets the backing URL with a Range header generated from off and len(p).
func (hs *HTTPStorage) ReadAt(p []byte, off int64) (n int, err error) {
	req, err := http.NewRequest(http.MethodGet, hs.URL, nil)
	if err != nil {
		return 0, err
	}

	req.Header.Set("range", fmt.Sprintf("bytes=%d-%d", off, off+int64(len(p))-1))

	res, err := hs.getClient().Do(req)
	if err != nil {
		return
	}

	defer res.Body.Close()

	if res.StatusCode != http.StatusPartialContent {
		return 0, fmt.Errorf("block device http request failed: GET %s: status %d != %d",
			hs.URL, res.StatusCode, http.StatusPartialContent)
	}

	n, err = res.Body.Read(p)
	if err == io.EOF && n == len(p) {
		err = nil
	}

	return
}

// Size sends a HEAD request to the backing URL and parses the Content-Length response header.
func (hs *HTTPStorage) Size() (int64, error) {
	res, err := hs.getClient().Head(hs.URL)
	if err != nil {
		return 0, err
	}

	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNotModified {
		return 0, fmt.Errorf("block device http request failed: HEAD %s: status %d", hs.URL, res.StatusCode)
	}

	cl := res.Header.Get("content-length")
	return strconv.ParseInt(cl, 10, 64)
}

func (hs *HTTPStorage) getClient() *http.Client {
	if hs.Client != nil {
		return hs.Client
	}

	return http.DefaultClient
}
