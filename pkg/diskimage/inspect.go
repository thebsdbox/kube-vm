package diskimage

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/diskfs/go-diskfs/filesystem/ext4"
)

type InspectOptions struct {
	BlocksOnly    bool
	IncludeBlocks bool
	MaxFiles      int
}

// FileMetadata comes from directory entries/inodes, never a followed symlink.
// Times are guest assertions, not independently verified event timestamps.
type FileMetadata struct {
	Type               string `json:"type"`
	Inode              uint32 `json:"inode"`
	Mode               string `json:"mode"`
	UID                uint32 `json:"uid"`
	GID                uint32 `json:"gid"`
	Links              uint16 `json:"links"`
	Size               int64  `json:"size_bytes"`
	Allocated          int64  `json:"allocated_bytes"`
	Modified           string `json:"modified_at"`
	Accessed           string `json:"accessed_at"`
	Changed            string `json:"inode_changed_at"`
	Created            string `json:"created_at,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	ContentError       string `json:"content_error,omitempty"`
	LinkTarget         string `json:"link_target,omitempty"`
	Major              uint32 `json:"device_major,omitempty"`
	Minor              uint32 `json:"device_minor,omitempty"`
	Flags              uint32 `json:"inode_flags"`
	XattrStorageSHA256 string `json:"xattr_storage_sha256,omitempty"`
}

type FileChange struct {
	Path           string        `json:"path"`
	Status         string        `json:"status"`
	Fields         []string      `json:"changed_fields,omitempty"`
	SizeDelta      int64         `json:"size_delta_bytes"`
	AllocatedDelta int64         `json:"allocated_delta_bytes"`
	Before         *FileMetadata `json:"before,omitempty"`
	After          *FileMetadata `json:"after,omitempty"`
}

type FileSummary struct {
	BaseEntries     int  `json:"base_entries"`
	CurrentEntries  int  `json:"current_entries"`
	Created         int  `json:"created"`
	Deleted         int  `json:"deleted"`
	Modified        int  `json:"modified"`
	ContentComplete bool `json:"content_hashes_complete"`
}

type Inspection struct {
	Version  int            `json:"report_version"`
	Base     Evidence       `json:"base"`
	Overlay  Evidence       `json:"overlay"`
	Storage  OverlaySummary `json:"storage"`
	Files    *FileSummary   `json:"file_summary,omitempty"`
	Changes  []FileChange   `json:"changes,omitempty"`
	Warnings []string       `json:"warnings"`
}

// Inspect compares a stable, offline overlay against its exact original base.
// Inputs are opened O_RDONLY. No mounting, journal replay or guest execution is
// performed. Use BlocksOnly for other filesystems or unsupported ext4 features.
func Inspect(ctx context.Context, basePath, overlayPath string, options InspectOptions) (report *Inspection, err error) {
	// Convert malformed-image panics in the filesystem dependency into errors.
	// This is not a sandbox: only inspect trusted images with this in-process API.
	defer func() {
		if recovered := recover(); recovered != nil {
			report, err = nil, fmt.Errorf("filesystem inspection failed on malformed or unsupported input: %v", recovered)
		}
	}()
	if options.MaxFiles < 0 {
		return nil, fmt.Errorf("max-files must be positive")
	}
	if options.MaxFiles == 0 {
		options.MaxFiles = 1000000
	}
	base, err := os.Open(basePath)
	if err != nil {
		return nil, fmt.Errorf("open base: %w", err)
	}
	defer base.Close()
	overlay, err := os.Open(overlayPath)
	if err != nil {
		return nil, fmt.Errorf("open overlay: %w", err)
	}
	defer overlay.Close()
	baseInfo, err := base.Stat()
	if err != nil {
		return nil, err
	}
	overlayInfo, err := overlay.Stat()
	if err != nil {
		return nil, err
	}
	if !baseInfo.Mode().IsRegular() || !overlayInfo.Mode().IsRegular() || os.SameFile(baseInfo, overlayInfo) {
		return nil, fmt.Errorf("base and overlay must be different regular files")
	}
	disk, summary, err := parseInspectionOverlay(ctx, base, overlay, baseInfo.Size(), overlayInfo.Size())
	if err != nil {
		return nil, err
	}
	report = &Inspection{
		Version:  1,
		Base:     Evidence{Path: basePath, Size: baseInfo.Size()},
		Overlay:  Evidence{Path: overlayPath, Size: overlayInfo.Size()},
		Storage:  summary,
		Warnings: []string{
			"Requires stable offline copies and the exact original base; the overlay header does not verify base identity.",
			"Record ordinals give write order, not timestamps or consistent filesystem transactions; retained versions are not recovered files.",
			"Guest timestamps may be missing or altered; inode change time is not creation time. Deletions and renames have no inferred event time.",
			"No journal replay, deleted-content recovery, process attribution or guest-cache capture is performed.",
			"Extended attributes are compared as storage fingerprints, not decoded ACLs or labels.",
			"Use trusted images: the in-process filesystem parser is not a sandbox for hostile evidence.",
		},
	}
	report.Base.SHA256, err = inspectionHash(ctx, io.NewSectionReader(base, 0, baseInfo.Size()))
	if err != nil {
		return nil, err
	}
	report.Overlay.SHA256, err = inspectionHash(ctx, io.NewSectionReader(overlay, 0, overlayInfo.Size()))
	if err != nil {
		return nil, err
	}
	clusters := make([]uint64, 0, len(disk.clusters))
	for cluster := range disk.clusters {
		clusters = append(clusters, cluster)
	}
	sort.Slice(clusters, func(i, j int) bool { return clusters[i] < clusters[j] })
	before, after := make([]byte, disk.clusterSize), make([]byte, disk.clusterSize)
	for _, cluster := range clusters {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ref := disk.clusters[cluster]
		if _, err := disk.readBase(before[:ref.Length], ref.Offset); err != nil {
			return nil, err
		}
		if _, err := overlay.ReadAt(after[:ref.Length], ref.dataOffset); err != nil {
			return nil, err
		}
		for i := int64(0); i < ref.Length; i++ {
			if before[i] != after[i] {
				ref.DifferentBytes++
			}
		}
		if ref.DifferentBytes != 0 {
			report.Storage.ChangedClusters++
		}
		report.Storage.DifferentBytes += ref.DifferentBytes
		if options.IncludeBlocks {
			report.Storage.Blocks = append(report.Storage.Blocks, ref.BlockChange)
		}
	}
	if !options.BlocksOnly {
		baseEntries, baseComplete, err := inspectFilesystem(ctx, base, baseInfo, options.MaxFiles, "base", &report.Warnings)
		if err != nil {
			return nil, fmt.Errorf("inspect base filesystem (use --blocks-only for block analysis): %w", err)
		}
		currentEntries, currentComplete, err := inspectFilesystem(ctx, disk, sizedFileInfo{baseInfo, disk.size}, options.MaxFiles, "current", &report.Warnings)
		if err != nil {
			return nil, fmt.Errorf("inspect current filesystem (use --blocks-only for block analysis): %w", err)
		}
		report.Changes, report.Files = compareFileInventories(baseEntries, currentEntries)
		report.Files.ContentComplete = baseComplete && currentComplete
	}
	// Detect common accidental live inspection. Same-size writes or adversarial
	// changes can escape this check, hence the explicit stable-copy requirement.
	for _, input := range []struct {
		file     *os.File
		original fs.FileInfo
	}{{base, baseInfo}, {overlay, overlayInfo}} {
		info, err := input.file.Stat()
		if err != nil {
			return nil, err
		}
		if info.Size() != input.original.Size() || !info.ModTime().Equal(input.original.ModTime()) {
			return nil, fmt.Errorf("input changed during inspection; stop the VM and use stable copies")
		}
	}
	return report, nil
}

// sizedFileInfo reports a grown overlay's guest-visible size.
type sizedFileInfo struct {
	fs.FileInfo
	size int64
}

func (i sizedFileInfo) Size() int64 { return i.size }

func inspectFilesystem(ctx context.Context, reader io.ReaderAt, info fs.FileInfo, maxFiles int, label string, warnings *[]string) (map[string]*FileMetadata, bool, error) {
	layout, err := checkExt4Layout(reader, false)
	if err != nil {
		return nil, false, err
	}
	layout.reader = reader
	var sb [1024]byte
	if _, err := reader.ReadAt(sb[:], 1024); err != nil {
		return nil, false, err
	}
	// s_state and s_feature_incompat (EXT4_FEATURE_INCOMPAT_RECOVER).
	if binary.LittleEndian.Uint16(sb[58:]) != 1 || binary.LittleEndian.Uint32(sb[96:])&4 != 0 {
		*warnings = append(*warnings, label+" filesystem is dirty or needs journal recovery: this is an unreplayed on-disk view and may omit recent changes.")
	}
	b := &inspectionBackend{SectionReader: io.NewSectionReader(reader, 0, info.Size()), info: info}
	filesystem, err := ext4.Read(b, info.Size(), 0, 512)
	if err != nil {
		return nil, false, err
	}
	defer filesystem.Close()
	entries := make(map[string]*FileMetadata)
	root, err := filesystem.Stat(".")
	if err != nil {
		return nil, false, err
	}
	metadata, err := inspectFileMetadata(ctx, root, layout, info.Size())
	if err != nil {
		return nil, false, err
	}
	if metadata.Type != "directory" {
		return nil, false, fmt.Errorf("root inode is not a directory")
	}
	entries["/"] = metadata
	complete := true
	directories := []string{"."}
	visited := map[uint32]bool{metadata.Inode: true}
	for len(directories) != 0 {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		directory := directories[len(directories)-1]
		directories = directories[:len(directories)-1]
		children, err := filesystem.ReadDir(directory)
		if err != nil {
			return nil, false, fmt.Errorf("read directory %q: %w", directory, err)
		}
		for _, child := range children {
			if len(entries) >= maxFiles {
				return nil, false, fmt.Errorf("filesystem entry limit %d exceeded", maxFiles)
			}
			if !fs.ValidPath(child.Name()) || path.Base(child.Name()) != child.Name() {
				return nil, false, fmt.Errorf("invalid guest directory entry")
			}
			name := path.Join(directory, child.Name())
			if len(name) > 4096 {
				return nil, false, fmt.Errorf("guest path exceeds inspection limit")
			}
			if _, exists := entries["/"+name]; exists {
				return nil, false, fmt.Errorf("duplicate guest path %q", name)
			}
			info, err := child.Info()
			if err != nil {
				return nil, false, err
			}
			metadata, err := inspectFileMetadata(ctx, info, layout, b.info.Size())
			if err != nil {
				return nil, false, fmt.Errorf("inspect %q: %w", name, err)
			}
			if child.IsDir() != (metadata.Type == "directory") ||
				(child.Type()&os.ModeSymlink != 0) != (metadata.Type == "symlink") {
				return nil, false, fmt.Errorf("directory entry and inode types disagree at %q", name)
			}
			entries["/"+name] = metadata
			if metadata.ContentError != "" {
				complete = false
				*warnings = append(*warnings, fmt.Sprintf("%s %q: content not hashed: %s", label, "/"+name, metadata.ContentError))
			}
			if child.IsDir() {
				if visited[metadata.Inode] {
					return nil, false, fmt.Errorf("directory inode cycle or alias at %q", name)
				}
				visited[metadata.Inode] = true
				directories = append(directories, name)
			}
		}
	}
	return entries, complete, nil
}

func inspectFileMetadata(ctx context.Context, info fs.FileInfo, layout ext4Layout, diskSize int64) (*FileMetadata, error) {
	stat, ok := info.Sys().(*ext4.StatT)
	if !ok || info.Size() < 0 {
		return nil, fmt.Errorf("invalid ext4 metadata")
	}
	raw, err := readExt4Inode(layout, stat.Ino)
	if err != nil {
		return nil, err
	}
	mode := binary.LittleEndian.Uint16(raw[:2])
	types := map[uint16]string{
		0x1000: "fifo",
		0x2000: "character_device",
		0x4000: "directory",
		0x6000: "block_device",
		0x8000: "file",
		0xa000: "symlink",
		0xc000: "socket",
	}
	metadata := &FileMetadata{
		Type:       types[mode&0xf000],
		Inode:      stat.Ino,
		Mode:       fmt.Sprintf("%04o", mode&0xfff),
		UID:        stat.UID,
		GID:        stat.GID,
		Links:      stat.Nlink,
		Size:       info.Size(),
		Modified:   info.ModTime().UTC().Format(time.RFC3339Nano),
		Accessed:   stat.AccessTime.UTC().Format(time.RFC3339Nano),
		Changed:    stat.ChangeTime.UTC().Format(time.RFC3339Nano),
		LinkTarget: stat.LinkTarget,
		Major:      stat.Major,
		Minor:      stat.Minor,
		Flags:      binary.LittleEndian.Uint32(raw[32:]),
	}
	if metadata.Type == "" {
		return nil, fmt.Errorf("unsupported inode type")
	}
	blocks := uint64(binary.LittleEndian.Uint32(raw[28:])) | uint64(binary.LittleEndian.Uint16(raw[116:]))<<32
	unit := int64(512)
	// EXT4_HUGE_FILE_FL makes i_blocks use filesystem-block units.
	if metadata.Flags&0x40000 != 0 {
		unit = layout.blockSize
	}
	if blocks > uint64(diskSize/unit) {
		return nil, fmt.Errorf("invalid allocated block count")
	}
	metadata.Allocated = int64(blocks) * unit
	if binary.LittleEndian.Uint16(raw[128:]) >= 24 && !stat.CreateTime.IsZero() {
		metadata.Created = stat.CreateTime.UTC().Format(time.RFC3339Nano)
	}
	metadata.XattrStorageSHA256, err = inspectXattrStorage(ctx, raw, layout, diskSize)
	if err != nil {
		return nil, err
	}
	if metadata.Type == "file" {
		metadata.SHA256, err = hashExt4File(ctx, raw, metadata.Size, layout, diskSize)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			metadata.ContentError = err.Error()
		}
	}
	return metadata, nil
}

func compareFileInventories(base, current map[string]*FileMetadata) ([]FileChange, *FileSummary) {
	summary := &FileSummary{BaseEntries: len(base), CurrentEntries: len(current)}
	paths := make([]string, 0, len(base)+len(current))
	for name := range base {
		paths = append(paths, name)
	}
	for name := range current {
		if base[name] == nil {
			paths = append(paths, name)
		}
	}
	sort.Strings(paths)
	changes := make([]FileChange, 0)
	for _, name := range paths {
		before, after := base[name], current[name]
		change := FileChange{Path: name, Before: before, After: after}
		switch {
		case before == nil:
			change.Status = "created"
			summary.Created++
		case after == nil:
			change.Status = "deleted"
			summary.Deleted++
		default:
			a, b := reflect.ValueOf(*before), reflect.ValueOf(*after)
			for i := 0; i < a.NumField(); i++ {
				if !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
					change.Fields = append(change.Fields, strings.Split(a.Type().Field(i).Tag.Get("json"), ",")[0])
				}
			}
			if len(change.Fields) == 0 {
				continue
			}
			change.Status = "modified"
			summary.Modified++
		}
		if after != nil {
			change.SizeDelta += after.Size
			change.AllocatedDelta += after.Allocated
		}
		if before != nil {
			change.SizeDelta -= before.Size
			change.AllocatedDelta -= before.Allocated
		}
		changes = append(changes, change)
	}
	return changes, summary
}