package diskimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diskfs/go-diskfs/filesystem/ext4"

	"kube-vm/virtio"
)

func makeInspectionOverlay(t *testing.T, data []byte, writes func(*virtio.COWStorage)) (string, string) {
	t.Helper()
	dir := t.TempDir()
	basePath, overlayPath := filepath.Join(dir, "base.img"), filepath.Join(dir, "vm.overlay")
	if err := os.WriteFile(basePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	overlay, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer overlay.Close()
	storage, err := virtio.OpenCOWStorage(&virtio.FileStorage{File: base}, overlay)
	if err != nil {
		t.Fatal(err)
	}
	if writes != nil {
		writes(storage)
	}
	if err := storage.Sync(); err != nil {
		t.Fatal(err)
	}
	return basePath, overlayPath
}

func TestInspectBlockHistoryAndEvidenceSafety(t *testing.T) {
	data := bytes.Repeat([]byte{'a'}, 8193)
	base, overlay := makeInspectionOverlay(t, data, func(storage *virtio.COWStorage) {
		for _, write := range []struct {
			off  int64
			data []byte
		}{{0, []byte("b")}, {0, []byte("a")}, {4095, []byte("XY")}, {8192, []byte("z")}} {
			if _, err := storage.WriteAt(write.data, write.off); err != nil {
				t.Fatal(err)
			}
		}
	})
	beforeBase, beforeOverlay := imageHash(t, base), imageHash(t, overlay)
	if err := os.Chmod(base, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(overlay, 0o400); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(context.Background(), base, overlay, InspectOptions{BlocksOnly: true, IncludeBlocks: true})
	if err != nil {
		t.Fatal(err)
	}
	s := report.Storage
	if s.Records != 5 || s.UniqueClusters != 3 || s.RepeatedWrites != 2 || s.HistoricalSize != 5*4096 || s.TouchedBytes != 8193 || s.DifferentBytes != 3 || s.ChangedClusters != 3 {
		t.Fatalf("unexpected summary: %+v", s)
	}
	if len(s.Blocks) != 3 || s.Blocks[0].FirstRecord != 1 || s.Blocks[0].LastRecord != 3 || s.Blocks[0].Records != 3 || s.Blocks[2].Length != 1 {
		t.Fatalf("unexpected history: %+v", s.Blocks)
	}
	if report.Base.SHA256 != hex.EncodeToString(beforeBase[:]) || report.Overlay.SHA256 != hex.EncodeToString(beforeOverlay[:]) || report.Files != nil {
		t.Fatalf("unexpected evidence: %+v", report)
	}
	if imageHash(t, base) != beforeBase || imageHash(t, overlay) != beforeOverlay {
		t.Fatal("inspection modified evidence")
	}
	baseHandle, err := os.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer baseHandle.Close()
	overlayHandle, err := os.Open(overlay)
	if err != nil {
		t.Fatal(err)
	}
	defer overlayHandle.Close()
	info, _ := overlayHandle.Stat()
	disk, _, err := parseInspectionOverlay(context.Background(), baseHandle, overlayHandle, int64(len(data)), info.Size())
	if err != nil {
		t.Fatal(err)
	}
	logical := make([]byte, len(data)+1)
	n, err := disk.ReadAt(logical, 0)
	if n != len(data) || err != io.EOF || logical[4095] != 'X' || logical[4096] != 'Y' || logical[8192] != 'z' {
		t.Fatalf("logical read: n=%d err=%v", n, err)
	}
	backend := &inspectionBackend{SectionReader: io.NewSectionReader(disk, 0, int64(len(data))), info: info}
	if _, err := backend.Writable(); err == nil {
		t.Fatal("inspection backend permits writes")
	}
	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInspectRestoredBytesAreNotCurrentDifferences(t *testing.T) {
	base, overlay := makeInspectionOverlay(t, make([]byte, 4096), func(s *virtio.COWStorage) {
		if _, err := s.WriteAt([]byte{1}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.WriteAt([]byte{0}, 0); err != nil {
			t.Fatal(err)
		}
	})
	report, err := Inspect(context.Background(), base, overlay, InspectOptions{BlocksOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if report.Storage.DifferentBytes != 0 || report.Storage.ChangedClusters != 0 || report.Storage.UniqueClusters != 1 || report.Storage.RepeatedWrites != 1 {
		t.Fatalf("unexpected summary: %+v", report.Storage)
	}
}

func appendInspectionRecord(b []byte, index, payload uint64) []byte {
	record := make([]byte, 8+4096)
	binary.LittleEndian.PutUint64(record, index)
	binary.LittleEndian.PutUint64(record[8:], payload)
	return append(b, record...)
}

func TestInspectGrownOverlay(t *testing.T) {
	data := bytes.Repeat([]byte{'a'}, 8193)
	base, overlay := makeInspectionOverlay(t, data, func(storage *virtio.COWStorage) {
		if _, err := storage.WriteAt([]byte("z"), 8192); err != nil {
			t.Fatal(err)
		}
		if err := storage.Grow(16384); err != nil {
			t.Fatal(err)
		}
		if _, err := storage.WriteAt([]byte("new"), 12288); err != nil {
			t.Fatal(err)
		}
	})
	report, err := Inspect(context.Background(), base, overlay, InspectOptions{BlocksOnly: true, IncludeBlocks: true})
	if err != nil {
		t.Fatal(err)
	}
	s := report.Storage
	if s.LogicalSize != 16384 || s.ResizeRecords != 1 || s.Records != 2 || s.UniqueClusters != 2 || s.HistoricalSize != 2*4096 ||
		s.TouchedBytes != 2*4096 || s.DifferentBytes != 4 || s.ChangedClusters != 2 {
		t.Fatalf("unexpected summary: %+v", s)
	}
	if len(s.Blocks) != 2 || s.Blocks[0].Cluster != 2 || s.Blocks[0].Length != 4096 || s.Blocks[1].Cluster != 3 || s.Blocks[1].FirstRecord != 2 {
		t.Fatalf("unexpected history: %+v", s.Blocks)
	}
	baseHandle, err := os.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer baseHandle.Close()
	overlayHandle, err := os.Open(overlay)
	if err != nil {
		t.Fatal(err)
	}
	defer overlayHandle.Close()
	info, _ := overlayHandle.Stat()
	disk, _, err := parseInspectionOverlay(context.Background(), baseHandle, overlayHandle, int64(len(data)), info.Size())
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 16384)
	copy(want, data)
	want[8192] = 'z'
	copy(want[12288:], "new")
	got := make([]byte, len(want))
	if n, err := disk.ReadAt(got, 0); n != len(want) || err != nil || !bytes.Equal(got, want) {
		t.Fatalf("grown logical read: n=%d err=%v", n, err)
	}
}

func TestInspectRejectsMalformedInputsWithoutRepair(t *testing.T) {
	base, overlay := makeInspectionOverlay(t, make([]byte, 4096), nil)
	header, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{"empty", func([]byte) []byte { return nil }},
		{"short-header", func(b []byte) []byte { return b[:20] }},
		{"magic", func(b []byte) []byte {
			b[0] = 'x'
			return b
		}},
		{"version", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[16:], 3)
			return b
		}},
		{"resize-in-version-1", func(b []byte) []byte {
			return appendInspectionRecord(b, cowResizeRecord, 8192)
		}},
		{"resize-shrinks", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[16:], 2)
			return appendInspectionRecord(b, cowResizeRecord, 2048)
		}},
		{"resize-unaligned", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[16:], 2)
			return appendInspectionRecord(b, cowResizeRecord, 8193)
		}},
		{"unknown-metadata", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[16:], 2)
			return appendInspectionRecord(b, cowMetadataRecord|2, 8192)
		}},
		{"cluster-before-resize", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[16:], 2)
			b = appendInspectionRecord(b, 1, 0)
			return appendInspectionRecord(b, cowResizeRecord, 8192)
		}},
		{"cluster-zero", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[20:], 0)
			return b
		}},
		{"cluster-huge", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[20:], 1<<31)
			return b
		}},
		{"size-mismatch", func(b []byte) []byte {
			binary.LittleEndian.PutUint64(b[24:], 8192)
			return b
		}},
		{"truncated-record", func(b []byte) []byte { return append(b, 0) }},
		{"cluster-outside-disk", func(b []byte) []byte {
			b = append(b, make([]byte, 4104)...)
			binary.LittleEndian.PutUint64(b[32:], 1)
			return b
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := filepath.Join(t.TempDir(), "bad.overlay")
			content := test.mutate(append([]byte(nil), header...))
			if err := os.WriteFile(bad, content, 0o400); err != nil {
				t.Fatal(err)
			}
			before := imageHash(t, bad)
			if _, err := Inspect(context.Background(), base, bad, InspectOptions{BlocksOnly: true}); err == nil {
				t.Fatal("accepted malformed overlay")
			}
			if before != imageHash(t, bad) {
				t.Fatal("malformed evidence repaired or changed")
			}
		})
	}
	if _, err := Inspect(context.Background(), base, base, InspectOptions{BlocksOnly: true}); err == nil {
		t.Fatal("accepted identical inputs")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Inspect(ctx, base, overlay, InspectOptions{BlocksOnly: true}); err != context.Canceled {
		t.Fatalf("cancellation: %v", err)
	}
	if _, err := Inspect(context.Background(), base, overlay, InspectOptions{MaxFiles: -1}); err == nil {
		t.Fatal("accepted negative limit")
	}
}

func TestInspectExt4CreatedDeletedModifiedAndSymlinks(t *testing.T) {
	for _, blockSize := range []string{"1024", "4096"} {
		t.Run(blockSize, func(t *testing.T) {
			original := makeBase(t, blockSize)
			seed := filepath.Join(t.TempDir(), "seed.overlay")
			if err := Provision(original, seed, []Entry{
				{Path: "/keep", Data: []byte("keep"), Mode: 0o640},
				{Path: "/changed", Data: []byte("before"), Mode: 0o600},
				{Path: "/deleted", Data: []byte("gone"), Mode: 0o600},
			}); err != nil {
				t.Fatal(err)
			}
			merged := openMerged(t, original, seed)
			base := filepath.Join(t.TempDir(), "baseline.img")
			f, err := os.OpenFile(base, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.CopyN(f, io.NewSectionReader(merged, 0, merged.info.Size()), merged.info.Size()); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			overlay := filepath.Join(t.TempDir(), "current.overlay")
			if err := Provision(base, overlay, []Entry{{Path: "/created", Data: []byte("new file"), Mode: 0o640, UID: 123, GID: 456}}); err != nil {
				t.Fatal(err)
			}
			current := openMerged(t, base, overlay)
			filesystem, err := ext4.Read(current, current.info.Size(), 0, 512)
			if err != nil {
				t.Fatal(err)
			}
			file, err := filesystem.OpenFile("changed", os.O_RDWR)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write([]byte("AFTER!")); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if err := filesystem.Chmod("changed", 0o640|os.ModeSetuid); err != nil {
				t.Fatal(err)
			}
			if err := filesystem.Chown("changed", 42, 43); err != nil {
				t.Fatal(err)
			}
			stamp := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := filesystem.Chtimes("changed", stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if err := filesystem.Symlink("/missing", "dangling"); err != nil {
				t.Fatal(err)
			}
			if err := filesystem.Symlink("loop", "loop"); err != nil {
				t.Fatal(err)
			}
			// go-diskfs v1.9.4 Remove clears the inode bitmap bit of the next inode
			// (missing the 1-based adjustment), so allocate nothing after it.
			if err := filesystem.Remove("deleted"); err != nil {
				t.Fatal(err)
			}
			if err := filesystem.Close(); err != nil {
				t.Fatal(err)
			}
			beforeBase, beforeOverlay := imageHash(t, base), imageHash(t, overlay)
			report, err := Inspect(context.Background(), base, overlay, InspectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			changes := make(map[string]FileChange)
			for _, change := range report.Changes {
				changes[change.Path] = change
			}
			if _, ok := changes["/keep"]; ok {
				t.Fatal("unchanged file was reported")
			}
			if changes["/created"].Status != "created" || changes["/deleted"].Status != "deleted" || changes["/changed"].Status != "modified" {
				t.Fatalf("unexpected changes: %+v", changes)
			}
			created, changed := changes["/created"].After, changes["/changed"]
			if created.UID != 123 || created.GID != 456 || created.Mode != "0640" || created.Size != 8 || changes["/created"].SizeDelta != 8 {
				t.Fatalf("created: %+v", created)
			}
			if changed.Before.SHA256 == changed.After.SHA256 || changed.After.Mode != "4640" || changed.After.UID != 42 || changed.SizeDelta != 0 || changed.After.Created != stamp.Format(time.RFC3339Nano) || changed.After.Modified != stamp.Format(time.RFC3339Nano) {
				t.Fatalf("modified: %+v", changed)
			}
			if changes["/deleted"].After != nil || changes["/deleted"].SizeDelta != -4 {
				t.Fatal("incorrect deletion")
			}
			if changes["/dangling"].After.LinkTarget != "/missing" || changes["/loop"].After.LinkTarget != "loop" {
				t.Fatal("symlink metadata missing")
			}
			if !report.Files.ContentComplete || report.Files.Created != 3 || report.Files.Deleted != 1 {
				t.Fatalf("summary: %+v", report.Files)
			}
			if imageHash(t, base) != beforeBase || imageHash(t, overlay) != beforeOverlay {
				t.Fatal("filesystem analysis modified inputs")
			}
			if _, err := Inspect(context.Background(), base, overlay, InspectOptions{MaxFiles: 1}); err == nil || !strings.Contains(err.Error(), "entry limit") {
				t.Fatalf("entry limit: %v", err)
			}
		})
	}
}

func TestCompareFileInventoriesFields(t *testing.T) {
	before := &FileMetadata{Type: "file", SHA256: "old", Size: 10, Allocated: 4096}
	after := &FileMetadata{Type: "file", SHA256: "new", Size: 12, Allocated: 8192}
	changes, summary := compareFileInventories(map[string]*FileMetadata{"/test": before}, map[string]*FileMetadata{"/test": after})
	if len(changes) != 1 || summary.Modified != 1 || changes[0].SizeDelta != 2 || changes[0].AllocatedDelta != 4096 || strings.Contains(strings.Join(changes[0].Fields, ","), "omitempty") {
		t.Fatalf("comparison: %+v", changes)
	}
}

func TestHashExt4SparseUnwrittenAndExtentTree(t *testing.T) {
	const blockSize = 1024
	disk := make([]byte, 16*blockSize)
	copy(disk[2*blockSize:], bytes.Repeat([]byte{'A'}, blockSize))
	copy(disk[3*blockSize:], bytes.Repeat([]byte{'B'}, blockSize))
	makeNode := func(node []byte, depth, count uint16) {
		binary.LittleEndian.PutUint16(node, 0xf30a)
		binary.LittleEndian.PutUint16(node[2:], count)
		binary.LittleEndian.PutUint16(node[4:], uint16((len(node)-12)/12))
		binary.LittleEndian.PutUint16(node[6:], depth)
	}
	makeLeaf := func(entry []byte, logical uint32, length uint16, physical uint32) {
		binary.LittleEndian.PutUint32(entry, logical)
		binary.LittleEndian.PutUint16(entry[4:], length)
		binary.LittleEndian.PutUint32(entry[8:], physical)
	}
	raw := make([]byte, 256)
	binary.LittleEndian.PutUint32(raw[32:], 0x80000)
	root := raw[40:100]
	makeNode(root, 1, 1)
	binary.LittleEndian.PutUint32(root[16:], 5)
	child := disk[5*blockSize : 6*blockSize]
	makeNode(child, 0, 2)
	makeLeaf(child[12:], 1, 1, 2)
	makeLeaf(child[24:], 3, 32769, 3)
	layout := ext4Layout{blockSize: blockSize, reader: bytes.NewReader(disk)}
	expected := make([]byte, 5*blockSize)
	copy(expected[blockSize:], bytes.Repeat([]byte{'A'}, blockSize))
	sum := sha256.Sum256(expected)
	got, err := hashExt4File(context.Background(), raw, int64(len(expected)), layout, int64(len(disk)))
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("sparse hash: %s %v", got, err)
	}
	// A malformed nested depth is rejected instead of recursing indefinitely.
	binary.LittleEndian.PutUint16(child[6:], 1)
	if _, err := hashExt4File(context.Background(), raw, int64(len(expected)), layout, int64(len(disk))); err == nil {
		t.Fatal("accepted invalid extent depth")
	}
}

func TestExt4MaximumInitializedExtentLength(t *testing.T) {
	root := make([]byte, 60)
	binary.LittleEndian.PutUint16(root, 0xf30a)
	binary.LittleEndian.PutUint16(root[2:], 1)
	binary.LittleEndian.PutUint16(root[4:], 4)
	binary.LittleEndian.PutUint16(root[16:], 0x8000)
	binary.LittleEndian.PutUint32(root[20:], 1)
	extents, err := inspectionExtents(context.Background(), root, ext4Layout{blockSize: 1024}, 32769*1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(extents) != 1 || extents[0].unwritten || extents[0].length != 32768*1024 {
		t.Fatalf("0x8000 must be an initialized 32768-block extent: %+v", extents)
	}
}

func TestInspectXattrStorageFingerprint(t *testing.T) {
	raw := make([]byte, 256)
	binary.LittleEndian.PutUint16(raw[128:], 32)
	layout := ext4Layout{blockSize: 1024}
	if hash, err := inspectXattrStorage(context.Background(), raw, layout, 4096); err != nil || hash != "" {
		t.Fatalf("unexpected empty xattr storage: %s %v", hash, err)
	}
	binary.LittleEndian.PutUint32(raw[160:], 0xea020000)
	first, err := inspectXattrStorage(context.Background(), raw, layout, 4096)
	if err != nil || first == "" {
		t.Fatalf("inline xattrs: %s %v", first, err)
	}
	raw[180] = 1
	second, err := inspectXattrStorage(context.Background(), raw, layout, 4096)
	if err != nil || first == second {
		t.Fatalf("inline xattr change not detected: %v", err)
	}
	disk := make([]byte, 4096)
	binary.LittleEndian.PutUint32(disk[1024:], 0xea020000)
	binary.LittleEndian.PutUint32(raw[104:], 1)
	layout.reader = bytes.NewReader(disk)
	third, err := inspectXattrStorage(context.Background(), raw, layout, 4096)
	if err != nil || third == second {
		t.Fatalf("external xattrs: %v", err)
	}
	binary.LittleEndian.PutUint32(raw[104:], 4)
	if _, err := inspectXattrStorage(context.Background(), raw, layout, 4096); err == nil {
		t.Fatal("accepted out-of-range xattr block")
	}
}

func TestInspectionLayoutAllowsUnreplayedDirtyExt4(t *testing.T) {
	base := makeBase(t, "4096")
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint16(data[1024+58:], 0)
	flags := binary.LittleEndian.Uint32(data[1024+96:])
	binary.LittleEndian.PutUint32(data[1024+96:], flags|4)
	reader := bytes.NewReader(data)
	if _, err := checkExt4(reader); err == nil {
		t.Fatal("provisioning must still reject dirty filesystems")
	}
	if _, err := checkExt4Layout(reader, false); err != nil {
		t.Fatalf("inspection geometry must allow unreplayed dirty ext4: %v", err)
	}
}