package virtio

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sync"
)

const defaultCOWClusterSize int64 = 4 << 10

const (
	// Version 1 overlays always expose exactly the base size. Version 2 adds
	// metadata records to the same fixed-stride log; it is written only once an
	// overlay is grown, so ungrown overlays stay readable by older releases.
	cowVersionFixed     uint32 = 1
	cowVersionResizable uint32 = 2

	// Record indexes with the top bit set carry metadata instead of a cluster.
	cowMetadataRecord uint64 = 1 << 63
	// A resize record's payload begins with the new little-endian virtual size.
	cowResizeRecord = cowMetadataRecord | 1

	// MaxCOWDiskSize bounds the guest-visible size of a grown overlay (1 PiB).
	MaxCOWDiskSize int64 = 1 << 50
)

var cowStorageMagic = [16]byte{'k', 'u', 'b', 'e', 'v', 'm', '-', 'c', 'o', 'w', '-', 'v', '1'}

type cowStorageHeader struct {
	Magic       [16]byte
	Version     uint32
	ClusterSize uint32
	Size        uint64
}

type cowClusterRef struct {
	dataOffset int64
}

// COWStorage is a copy-on-write block storage layer backed by a read-only base
// device plus an append-only overlay file. The guest-visible size starts at
// the base size and may be grown; bytes beyond the base read as zeros.
type COWStorage struct {
	Base    BlockStorage
	Overlay *os.File

	mu          sync.RWMutex
	version     uint32
	clusterSize int64
	baseSize    int64
	size        int64
	appendOff   int64
	clusters    map[int64]cowClusterRef
}

// OpenCOWStorage creates or opens a persistent copy-on-write overlay for base.
func OpenCOWStorage(base BlockStorage, overlay *os.File) (*COWStorage, error) {
	return openCOWStorage(base, overlay, defaultCOWClusterSize)
}

func openCOWStorage(base BlockStorage, overlay *os.File, clusterSize int64) (*COWStorage, error) {
	if base == nil {
		return nil, fmt.Errorf("cow storage requires a base device")
	}
	if overlay == nil {
		return nil, fmt.Errorf("cow storage requires an overlay file")
	}
	if clusterSize <= 0 {
		return nil, fmt.Errorf("cow storage cluster size must be positive")
	}

	size, err := base.Size()
	if err != nil {
		return nil, fmt.Errorf("cow storage base size: %w", err)
	}

	st, err := overlay.Stat()
	if err != nil {
		return nil, fmt.Errorf("cow storage stat overlay: %w", err)
	}

	cs := &COWStorage{
		Base:        base,
		Overlay:     overlay,
		version:     cowVersionFixed,
		clusterSize: clusterSize,
		baseSize:    size,
		size:        size,
		clusters:    make(map[int64]cowClusterRef),
	}

	if st.Size() == 0 {
		if err := cs.writeHeader(); err != nil {
			return nil, err
		}
		return cs, nil
	}

	if err := cs.load(st.Size()); err != nil {
		return nil, err
	}

	return cs, nil
}

// ValidateCOWGrowth checks a requested guest-visible size against the current
// size. Overlays only grow, and virtio-blk capacity is in 512-byte sectors.
func ValidateCOWGrowth(size, current int64) error {
	switch {
	case size < current:
		return fmt.Errorf("cow storage cannot shrink from %d to %d bytes", current, size)
	case size%512 != 0:
		return fmt.Errorf("cow storage size %d is not a multiple of 512 bytes", size)
	case size > MaxCOWDiskSize:
		return fmt.Errorf("cow storage size %d exceeds the %d byte limit", size, MaxCOWDiskSize)
	}
	return nil
}

// BaseSize returns the size of the read-only base device.
func (cs *COWStorage) BaseSize() int64 {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return cs.baseSize
}

// Grow durably extends the guest-visible size. New space reads as zeros and is
// allocated in the overlay only when written. Equal sizes are a no-op. Callers
// must notify a running guest (for example via virtio config change) and grow
// the guest filesystem separately.
func (cs *COWStorage) Grow(size int64) (err error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if size == cs.size {
		return nil
	}
	if err := ValidateCOWGrowth(size, cs.size); err != nil {
		return err
	}
	if cs.version < cowVersionResizable {
		// An upgraded header without resize records is still a valid overlay.
		var version [4]byte
		binary.LittleEndian.PutUint32(version[:], cowVersionResizable)
		if _, err := cs.Overlay.WriteAt(version[:], 16); err != nil {
			return fmt.Errorf("cow storage write header version: %w", err)
		}
		if err := cs.Overlay.Sync(); err != nil {
			return fmt.Errorf("cow storage sync header version: %w", err)
		}
		cs.version = cowVersionResizable
	}
	record := make([]byte, 8+cs.clusterSize)
	binary.LittleEndian.PutUint64(record, cowResizeRecord)
	binary.LittleEndian.PutUint64(record[8:], uint64(size))
	defer func() {
		if err != nil {
			// Keep the log consistent with the unchanged in-memory size.
			_ = cs.Overlay.Truncate(cs.appendOff)
		}
	}()
	if _, err := cs.Overlay.WriteAt(record, cs.appendOff); err != nil {
		return fmt.Errorf("cow storage write resize record: %w", err)
	}
	if err := cs.Overlay.Sync(); err != nil {
		return fmt.Errorf("cow storage sync resize record: %w", err)
	}
	cs.appendOff += int64(len(record))
	cs.size = size
	return nil
}

func (cs *COWStorage) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	cs.mu.RLock()
	defer cs.mu.RUnlock()

	if off < 0 {
		return 0, fmt.Errorf("cow storage read negative offset %d", off)
	}
	if off >= cs.size || off+int64(len(p)) > cs.size {
		return 0, io.EOF
	}

	total := 0
	for total < len(p) && off+int64(total) < cs.size {
		curOff := off + int64(total)
		cluster := curOff / cs.clusterSize
		clusterOff := curOff % cs.clusterSize
		chunk := minInt64(int64(len(p)-total), cs.clusterDataLen(cluster)-clusterOff)

		var n int
		var err error
		if ref, ok := cs.clusters[cluster]; ok {
			n, err = cs.Overlay.ReadAt(p[total:total+int(chunk)], ref.dataOffset+clusterOff)
		} else {
			n, err = cs.readBaseLocked(p[total:total+int(chunk)], curOff)
		}
		total += n
		if err != nil && err != io.EOF {
			return total, err
		}
		if int64(n) != chunk {
			return total, io.EOF
		}
	}

	if total < len(p) {
		return total, io.EOF
	}
	return total, nil
}

func (cs *COWStorage) WriteAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	cs.mu.Lock()
	defer cs.mu.Unlock()

	if off < 0 {
		return 0, fmt.Errorf("cow storage write negative offset %d", off)
	}
	if off >= cs.size || off+int64(len(p)) > cs.size {
		return 0, io.EOF
	}

	written := 0
	for written < len(p) {
		curOff := off + int64(written)
		cluster := curOff / cs.clusterSize
		clusterOff := int(curOff % cs.clusterSize)
		chunk := int(minInt64(int64(len(p)-written), cs.clusterSize-int64(clusterOff)))

		buf := make([]byte, cs.clusterSize)
		if err := cs.readClusterLocked(cluster, buf); err != nil {
			return written, err
		}
		copy(buf[clusterOff:clusterOff+chunk], p[written:written+chunk])

		if err := cs.appendClusterLocked(cluster, buf); err != nil {
			return written, err
		}
		written += chunk
	}

	return written, nil
}

func (cs *COWStorage) Size() (int64, error) {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return cs.size, nil
}

func (cs *COWStorage) Sync() error {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	if err := cs.Overlay.Sync(); err != nil {
		return err
	}
	return nil
}

func (cs *COWStorage) writeHeader() error {
	h := cowStorageHeader{
		Magic:       cowStorageMagic,
		Version:     cs.version,
		ClusterSize: uint32(cs.clusterSize),
		Size:        uint64(cs.baseSize),
	}
	buf := new(bytes.Buffer)
	if err := binary.Write(buf, binary.LittleEndian, h); err != nil {
		return fmt.Errorf("cow storage encode header: %w", err)
	}
	if _, err := cs.Overlay.WriteAt(buf.Bytes(), 0); err != nil {
		return fmt.Errorf("cow storage write header: %w", err)
	}
	cs.appendOff = int64(buf.Len())
	return nil
}

// load replays the overlay log. The header size always records the base size;
// version 2 resize records then set the guest-visible size.
func (cs *COWStorage) load(overlaySize int64) error {
	var h cowStorageHeader
	size := int64(binary.Size(h))
	buf := make([]byte, size)
	if _, err := io.ReadFull(io.NewSectionReader(cs.Overlay, 0, size), buf); err != nil {
		return fmt.Errorf("cow storage read header: %w", err)
	}
	if err := binary.Read(bytes.NewReader(buf), binary.LittleEndian, &h); err != nil {
		return fmt.Errorf("cow storage decode header: %w", err)
	}
	if h.Magic != cowStorageMagic {
		return fmt.Errorf("cow storage magic mismatch")
	}
	if h.Version != cowVersionFixed && h.Version != cowVersionResizable {
		return fmt.Errorf("cow storage version %d unsupported", h.Version)
	}
	if h.ClusterSize == 0 {
		return fmt.Errorf("cow storage invalid cluster size 0")
	}
	if int64(h.Size) != cs.baseSize {
		return fmt.Errorf("cow storage base size mismatch: overlay=%d base=%d", h.Size, cs.baseSize)
	}

	cs.version = h.Version
	cs.clusterSize = int64(h.ClusterSize)
	cs.size = cs.baseSize
	cs.appendOff = size

	entrySize := int64(8) + cs.clusterSize
	for cs.appendOff < overlaySize {
		if overlaySize-cs.appendOff < entrySize {
			return fmt.Errorf("cow storage overlay truncated at offset %d", cs.appendOff)
		}

		clusterBuf := make([]byte, 16)
		if _, err := cs.Overlay.ReadAt(clusterBuf, cs.appendOff); err != nil {
			return fmt.Errorf("cow storage read record header: %w", err)
		}
		index := binary.LittleEndian.Uint64(clusterBuf)
		if index&cowMetadataRecord != 0 {
			if cs.version < cowVersionResizable || index != cowResizeRecord {
				return fmt.Errorf("cow storage unsupported metadata record %#x at offset %d", index, cs.appendOff)
			}
			newSize := binary.LittleEndian.Uint64(clusterBuf[8:])
			if newSize > uint64(MaxCOWDiskSize) {
				return fmt.Errorf("cow storage resize record at offset %d exceeds the size limit", cs.appendOff)
			}
			if err := ValidateCOWGrowth(int64(newSize), cs.size); err != nil {
				return fmt.Errorf("cow storage invalid resize record at offset %d: %w", cs.appendOff, err)
			}
			cs.size = int64(newSize)
		} else {
			cluster := int64(index)
			if cluster >= (cs.size+cs.clusterSize-1)/cs.clusterSize {
				return fmt.Errorf("cow storage record at offset %d has out-of-range cluster %d", cs.appendOff, cluster)
			}
			cs.clusters[cluster] = cowClusterRef{dataOffset: cs.appendOff + 8}
		}
		cs.appendOff += entrySize
	}

	return nil
}

// readBaseLocked reads guest bytes not present in the overlay. Space beyond
// the base device (after growth) reads as zeros.
func (cs *COWStorage) readBaseLocked(dst []byte, off int64) (int, error) {
	n := 0
	if off < cs.baseSize {
		want := minInt64(int64(len(dst)), cs.baseSize-off)
		got, err := cs.Base.ReadAt(dst[:want], off)
		if err != nil && err != io.EOF {
			return got, err
		}
		if int64(got) != want {
			return got, io.EOF
		}
		n = got
	}
	clear(dst[n:])
	return len(dst), nil
}

func (cs *COWStorage) readClusterLocked(cluster int64, dst []byte) error {
	if int64(len(dst)) < cs.clusterSize {
		return fmt.Errorf("cow storage cluster buffer too small")
	}
	clear(dst)
	if ref, ok := cs.clusters[cluster]; ok {
		if _, err := io.ReadFull(io.NewSectionReader(cs.Overlay, ref.dataOffset, cs.clusterSize), dst[:cs.clusterSize]); err != nil {
			return fmt.Errorf("cow storage read overlay cluster %d: %w", cluster, err)
		}
		return nil
	}

	valid := minInt64(cs.clusterDataLen(cluster), cs.baseSize-cluster*cs.clusterSize)
	if valid <= 0 {
		return nil
	}
	if _, err := cs.Base.ReadAt(dst[:valid], cluster*cs.clusterSize); err != nil && err != io.EOF {
		return fmt.Errorf("cow storage read base cluster %d: %w", cluster, err)
	}
	return nil
}

func (cs *COWStorage) appendClusterLocked(cluster int64, data []byte) error {
	if int64(len(data)) < cs.clusterSize {
		return fmt.Errorf("cow storage cluster data too short")
	}

	head := make([]byte, 8)
	binary.LittleEndian.PutUint64(head, uint64(cluster))
	if _, err := cs.Overlay.WriteAt(head, cs.appendOff); err != nil {
		return fmt.Errorf("cow storage write record header: %w", err)
	}
	dataOff := cs.appendOff + int64(len(head))
	if _, err := cs.Overlay.WriteAt(data[:cs.clusterSize], dataOff); err != nil {
		return fmt.Errorf("cow storage write cluster: %w", err)
	}
	cs.clusters[cluster] = cowClusterRef{dataOffset: dataOff}
	cs.appendOff = dataOff + cs.clusterSize
	return nil
}

func (cs *COWStorage) clusterDataLen(cluster int64) int64 {
	remaining := cs.size - cluster*cs.clusterSize
	if remaining <= 0 {
		return 0
	}
	if remaining < cs.clusterSize {
		return remaining
	}
	return cs.clusterSize
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
