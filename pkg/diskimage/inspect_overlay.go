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
	base, overlay     *os.File
	size, clusterSize int64
	clusters          map[uint64]*inspectionCluster
}

func parseInspectionOverlay(ctx context.Context, base, overlay *os.File, baseSize, overlaySize int64) (*inspectionDisk, OverlaySummary, error) {
	var summary OverlaySummary
	var header [32]byte
	if _, err := overlay.ReadAt(header[:], 0); err != nil {
		return nil, summary, fmt.Errorf("read CoW header: %w", err)
	}
	var magic [16]byte
	copy(magic[:], "kubevm-cow-v1")
	if !bytes.Equal(header[:16], magic[:]) || binary.LittleEndian.Uint32(header[16:20]) != 1 {
		return nil, summary, fmt.Errorf("unsupported CoW magic or version (expected kubevm-cow-v1)")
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
		size:        baseSize,
		clusterSize: clusterSize,
		clusters:    make(map[uint64]*inspectionCluster),
	}
	summary.LogicalSize, summary.ClusterSize = baseSize, clusterSize
	summary.Records = uint64((overlaySize - 32) / entrySize)
	summary.HistoricalSize = int64(summary.Records) * clusterSize
	var record [8]byte
	for off, ordinal := int64(32), uint64(1); off < overlaySize; off, ordinal = off+entrySize, ordinal+1 {
		if err := ctx.Err(); err != nil {
			return nil, summary, err
		}
		if _, err := overlay.ReadAt(record[:], off); err != nil {
			return nil, summary, err
		}
		cluster := binary.LittleEndian.Uint64(record[:])
		if cluster > uint64((baseSize-1)/clusterSize) {
			return nil, summary, fmt.Errorf("CoW record %d has out-of-range cluster %d", ordinal, cluster)
		}
		ref := disk.clusters[cluster]
		if ref == nil {
			length := min(clusterSize, baseSize-int64(cluster)*clusterSize)
			ref = &inspectionCluster{
				BlockChange: BlockChange{
					Cluster:     cluster,
					Offset:      int64(cluster) * clusterSize,
					Length:      length,
					FirstRecord: ordinal,
				},
			}
			disk.clusters[cluster] = ref
			summary.TouchedBytes += length
		}
		ref.dataOffset, ref.LastRecord = off+8, ordinal
		ref.Records++
	}
	summary.UniqueClusters = uint64(len(disk.clusters))
	summary.RepeatedWrites = summary.Records - summary.UniqueClusters
	return disk, summary, nil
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
		reader, readOff := d.base, off
		if ref := d.clusters[cluster]; ref != nil {
			reader, readOff = d.overlay, ref.dataOffset+off%d.clusterSize
		}
		n, err := reader.ReadAt(p[total:total+int(length)], readOff)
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
