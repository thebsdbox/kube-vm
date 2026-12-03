package diskimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/diskfs/go-diskfs/backend"

	"kube-vm/virtio"
)

// Evidence identifies the input bytes, not their provenance. The v1 overlay
// header does not bind an overlay to a particular base image.
type Evidence struct {
	Path   string `json:"path"`
	Size   int64  `json:"size_bytes"`
	SHA256 string `json:"sha256"`
}

// BlockChange describes one cluster's retained history. Record ordinals start
// at one and indicate sequence only, never timestamps or guest transactions.
type BlockChange struct {
	Cluster        uint64 `json:"cluster"`
	Offset         int64  `json:"disk_offset"`
	Length         int64  `json:"length_bytes"`
	Records        uint64 `json:"records"`
	FirstRecord    uint64 `json:"first_record"`
	LastRecord     uint64 `json:"last_record"`
	DifferentBytes int64  `json:"different_bytes"`
}

type OverlaySummary struct {
	LogicalSize     int64         `json:"logical_size_bytes"`
	ClusterSize     int64         `json:"cluster_size_bytes"`
	Records         uint64        `json:"records"`
	ResizeRecords   uint64        `json:"resize_records,omitempty"`
	UniqueClusters  uint64        `json:"unique_clusters"`
	RepeatedWrites  uint64        `json:"repeated_cluster_writes"`
	HistoricalSize  int64         `json:"historical_payload_bytes"`
	TouchedBytes    int64         `json:"touched_bytes"`
	ChangedClusters uint64        `json:"changed_clusters"`
	DifferentBytes  int64         `json:"different_bytes"`
	Blocks          []BlockChange `json:"blocks,omitempty"`
}

type inspectionCluster struct {
	dataOffset int64
	BlockChange
}

// inspectionDisk is independent of the writable storage opener: even an empty
// or damaged input must never be initialized, repaired, synced or truncated.
type inspectionDisk struct {
	base, overlay               *os.File
	baseSize, size, clusterSize int64
	clusters                    map[uint64]*inspectionCluster
}

const (
	// Version 2 overlays (written once a disk is grown) add metadata records,
	// flagged by the top bit of the record index, to the version 1 log.
	cowMetadataRecord = uint64(1) << 63
	cowResizeRecord   = cowMetadataRecord | 1
)

func parseInspectionOverlay(ctx context.Context, base, overlay *os.File, baseSize, overlaySize int64) (*inspectionDisk, OverlaySummary, error) {
	var summary OverlaySummary
	var header [32]byte
	if _, err := overlay.ReadAt(header[:], 0); err != nil {
		return nil, summary, fmt.Errorf("read CoW header: %w", err)
	}
	var magic [16]byte
	copy(magic[:], "kubevm-cow-v1")
	version := binary.LittleEndian.Uint32(header[16:20])
	if !bytes.Equal(header[:16], magic[:]) || (version != 1 && version != 2) {
		return nil, summary, fmt.Errorf("unsupported CoW magic or version (expected kubevm-cow-v1 version 1 or 2)")
	}
	clusterSize := int64(binary.LittleEndian.Uint32(header[20:24]))
	size := binary.LittleEndian.Uint64(header[24:32])
	// Bound allocations when inspecting corrupt input. Current kube-vm uses 4 KiB.
	if clusterSize < 512 || clusterSize > 1<<20 || clusterSize&(clusterSize-1) != 0 {
		return nil, summary, fmt.Errorf("unsupported CoW cluster size %d", clusterSize)
	}
	if baseSize <= 0 || size != uint64(baseSize) {
		return nil, summary, fmt.Errorf("CoW base size mismatch: overlay=%d base=%d", size, baseSize)
	}
	entrySize := 8 + clusterSize
	if (overlaySize-32)%entrySize != 0 {
		return nil, summary, fmt.Errorf("truncated CoW record: input is not modified or repaired")
	}
	disk := &inspectionDisk{
		base:        base,
		overlay:     overlay,
		baseSize:    baseSize,
		size:        baseSize,
		clusterSize: clusterSize,
		clusters:    make(map[uint64]*inspectionCluster),
	}
	var record [16]byte
	for off, ordinal := int64(32), uint64(1); off < overlaySize; off = off + entrySize {
		if err := ctx.Err(); err != nil {
			return nil, summary, err
		}
		if _, err := overlay.ReadAt(record[:], off); err != nil {
			return nil, summary, err
		}
		cluster := binary.LittleEndian.Uint64(record[:8])
		if cluster&cowMetadataRecord != 0 && version >= 2 {
			grown := binary.LittleEndian.Uint64(record[8:])
			if cluster != cowResizeRecord {
				return nil, summary, fmt.Errorf("unsupported CoW metadata record %#x at offset %d", cluster, off)
			}
			if grown > uint64(virtio.MaxCOWDiskSize) || virtio.ValidateCOWGrowth(int64(grown), disk.size) != nil {
				return nil, summary, fmt.Errorf("invalid CoW resize record at offset %d", off)
			}
			disk.size = int64(grown)
			summary.ResizeRecords++
			continue
		}
		if cluster > uint64((disk.size-1)/clusterSize) {
			return nil, summary, fmt.Errorf("CoW record %d has out-of-range cluster %d", ordinal, cluster)
		}
		ref := disk.clusters[cluster]
		if ref == nil {
			ref = &inspectionCluster{
				BlockChange: BlockChange{
					Cluster:     cluster,
					Offset:      int64(cluster) * clusterSize,
					FirstRecord: ordinal,
				},
			}
			disk.clusters[cluster] = ref
		}
		ref.dataOffset, ref.LastRecord = off+8, ordinal
		ref.Records++
		summary.Records++
		ordinal++
	}
	for _, ref := range disk.clusters {
		// Lengths use the final guest-visible size, so a partial final base
		// cluster counts in full once the disk has grown past it.
		ref.Length = min(clusterSize, disk.size-ref.Offset)
		summary.TouchedBytes += ref.Length
	}
	summary.LogicalSize, summary.ClusterSize = disk.size, clusterSize
	summary.HistoricalSize = int64(summary.Records) * clusterSize
	summary.UniqueClusters = uint64(len(disk.clusters))
	summary.RepeatedWrites = summary.Records - summary.UniqueClusters
	return disk, summary, nil
}

// readBase reads original guest bytes; space beyond the base reads as zeros.
func (d *inspectionDisk) readBase(p []byte, off int64) (int, error) {
	clear(p)
	if off >= d.baseSize {
		return len(p), nil
	}
	want := min(int64(len(p)), d.baseSize-off)
	n, err := d.base.ReadAt(p[:want], off)
	if int64(n) == want {
		return len(p), nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (d *inspectionDisk) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative disk offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= d.size {
		return 0, io.EOF
	}
	total := 0
	for total < len(p) && off < d.size {
		cluster := uint64(off / d.clusterSize)
		length := min(int64(len(p)-total), d.clusterSize-off%d.clusterSize, d.size-off)
		var n int
		var err error
		if ref := d.clusters[cluster]; ref != nil {
			n, err = d.overlay.ReadAt(p[total:total+int(length)], ref.dataOffset+off%d.clusterSize)
		} else {
			n, err = d.readBase(p[total:total+int(length)], off)
		}
		total, off = total+n, off+int64(n)
		if err != nil {
			return total, err
		}
		if int64(n) != length {
			return total, io.ErrUnexpectedEOF
		}
	}
	if total < len(p) {
		return total, io.EOF
	}
	return total, nil
}

type inspectionBackend struct {
	*io.SectionReader
	info fs.FileInfo
}

var _ backend.Storage = (*inspectionBackend)(nil)

func (b *inspectionBackend) Stat() (fs.FileInfo, error) {
	return b.info, nil
}

func (b *inspectionBackend) Close() error {
	return nil
}

func (b *inspectionBackend) Path() string {
	return ""
}

func (b *inspectionBackend) Sys() (*os.File, error) {
	return nil, backend.ErrNotSuitable
}

func (b *inspectionBackend) Writable() (backend.WritableFile, error) {
	return nil, backend.ErrIncorrectOpenMode
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func inspectionHash(ctx context.Context, reader io.Reader) (string, error) {
	hash := sha256.New()
	if _, err := io.CopyBuffer(hash, contextReader{ctx, reader}, make([]byte, 128<<10)); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
