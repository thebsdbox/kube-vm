// Package diskimage provisions files into a private CoW overlay before VM boot.
package diskimage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/diskfs/go-diskfs/filesystem/ext4"

	"kube-vm/pkg/imageauth"
	"kube-vm/virtio"
)

// Entry describes a new guest file or an explicitly configured directory.
// Path is an absolute, canonical guest path. Existing files are never replaced.
type Entry struct {
	Path      string
	Data      []byte
	Mode      os.FileMode
	UID, GID  int
	Directory bool
}

type ext4Layout struct {
	blockSize      int64
	checksums      bool
	inodeSize      uint16
	inodesPerGroup uint32
	descriptorSize uint16
	groupCount     uint64
	reader         io.ReaderAt
}

// Provision opens a trusted, clean, unmounted raw ext4 base read-only and creates
// a new 0600 overlay. All filesystem data and metadata writes go to the overlay.
// Missing guest parents are created as 0700; existing parents are unchanged
// unless explicitly listed as directory entries. On failure the overlay is removed.
// Signed bases are verified and sealed according to operator environment policy.
// Unsigned legacy bases must be kept immutable by the caller. Do not attach the
// overlay until success. Neither it nor its historical records are encrypted.
func Provision(basePath, overlayPath string, entries []Entry) (err error) {
	if len(entries) == 0 {
		return fmt.Errorf("at least one entry is required")
	}
	return provision(basePath, overlayPath, entries, nil)
}

func provision(basePath, overlayPath string, entries []Entry, prepare func(*ext4.FileSystem, ext4Layout) (func() error, error)) (err error) {
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if err := validateEntry(entry); err != nil {
			return err
		}
		if seen[entry.Path] {
			return fmt.Errorf("duplicate guest path %q", entry.Path)
		}
		seen[entry.Path] = true
	}
	policy, err := imageauth.PolicyFromEnv()
	if err != nil {
		return err
	}
	base, digest, verified, err := imageauth.Open(basePath, policy)
	if err != nil {
		return fmt.Errorf("open base: %w", err)
	}
	defer base.Close()
	info, err := base.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("base must be a regular raw ext4 image")
	}
	layout, err := checkExt4(base)
	if err != nil {
		return err
	}
	overlay, err := os.OpenFile(overlayPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create private overlay: %w", err)
	}
	defer func() {
		err = errors.Join(err, overlay.Close())
		if err != nil {
			err = errors.Join(err, os.Remove(overlayPath))
		}
	}()
	baseStorage := &virtio.FileStorage{File: base}
	if verified {
		baseStorage.AuthenticatedDigest = &digest
		baseStorage.LegacyOverlayAllowed = !policy.Required
	}
	storage, err := virtio.OpenCOWStorage(baseStorage, overlay)
	if err != nil {
		return err
	}
	b, err := newBackend(storage, info)
	if err != nil {
		return err
	}
	layout.reader = b
	if err := guardUninitializedBitmaps(b, layout); err != nil {
		return err
	}
	filesystem, err := ext4.Read(b, info.Size(), 0, 512)
	if err != nil {
		return fmt.Errorf("open ext4: %w", err)
	}
	defer func() { err = errors.Join(err, filesystem.Close()) }()
	var apply func() error
	if prepare != nil {
		apply, err = prepare(filesystem, layout)
		if err != nil {
			return err
		}
	}
	if apply != nil {
		if err := apply(); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		if err := inject(filesystem, entry, layout); err != nil {
			return fmt.Errorf("provision %q: %w", entry.Path, err)
		}
	}
	return storage.Sync()
}

func validateEntry(entry Entry) error {
	if !strings.HasPrefix(entry.Path, "/") || entry.Path == "/" ||
		path.Clean(entry.Path) != entry.Path || strings.ContainsRune(entry.Path, 0) {
		return fmt.Errorf("guest path must be absolute, canonical, and not root: %q", entry.Path)
	}
	if !fs.ValidPath(strings.TrimPrefix(entry.Path, "/")) {
		return fmt.Errorf("invalid guest path %q", entry.Path)
	}
	for _, component := range strings.Split(strings.TrimPrefix(entry.Path, "/"), "/") {
		if len(component) > 255 {
			return fmt.Errorf("guest path component exceeds ext4's 255-byte name limit")
		}
	}
	if entry.Mode&^os.FileMode(0o777) != 0 {
		return fmt.Errorf("guest permissions must contain only permission bits")
	}
	if entry.UID < 0 || entry.GID < 0 || uint64(entry.UID) > 0xffffffff || uint64(entry.GID) > 0xffffffff {
		return fmt.Errorf("guest UID and GID must be unsigned 32-bit integers")
	}
	if entry.Directory && len(entry.Data) != 0 {
		return fmt.Errorf("directory entry cannot contain file data")
	}
	return nil
}

// go-diskfs does not replay the journal. Restrict provisioning to clean images
// with the conventional ext4 features used by the repository's image builder.
func checkExt4(base io.ReaderAt) (ext4Layout, error) {
	var layout ext4Layout
	sb := make([]byte, 1024)
	if _, err := base.ReadAt(sb, 1024); err != nil {
		return layout, fmt.Errorf("read ext4 superblock: %w", err)
	}
	if binary.LittleEndian.Uint16(sb[56:]) != 0xef53 {
		return layout, fmt.Errorf("base must contain a raw ext4 filesystem, without a partition table")
	}
	if binary.LittleEndian.Uint16(sb[58:]) != 1 {
		return layout, fmt.Errorf("ext4 base is not clean; unmount and check it before provisioning")
	}
	compat := binary.LittleEndian.Uint32(sb[92:])
	incompat := binary.LittleEndian.Uint32(sb[96:])
	roCompat := binary.LittleEndian.Uint32(sb[100:])
	const supportedCompat = 0x4 | 0x8 | 0x10 | 0x20 | 0x200
	const supportedIncompat = 0x2 | 0x40 | 0x80 | 0x200 | 0x2000
	const supportedROCompat = 0x1 | 0x2 | 0x8 | 0x10 | 0x20 | 0x40 | 0x400
	if incompat&0x40 == 0 || compat & ^uint32(supportedCompat) != 0 ||
		incompat & ^uint32(supportedIncompat) != 0 || roCompat & ^uint32(supportedROCompat) != 0 {
		return layout, fmt.Errorf("unsupported ext4 features (compat=%#x incompat=%#x ro_compat=%#x); journal recovery and nonstandard features are not supported", compat, incompat, roCompat)
	}
	logBlockSize := binary.LittleEndian.Uint32(sb[24:])
	if logBlockSize > 6 {
		return layout, fmt.Errorf("unsupported ext4 block size")
	}
	layout.blockSize = int64(1024) << logBlockSize
	layout.checksums = roCompat&0x400 != 0
	layout.inodeSize = binary.LittleEndian.Uint16(sb[88:])
	layout.inodesPerGroup = binary.LittleEndian.Uint32(sb[40:])
	layout.descriptorSize = 32
	if incompat&0x80 != 0 {
		layout.descriptorSize = binary.LittleEndian.Uint16(sb[254:])
	}
	if layout.inodeSize < 256 || int64(layout.inodeSize) > layout.blockSize ||
		layout.inodeSize&(layout.inodeSize-1) != 0 || layout.inodesPerGroup == 0 ||
		(layout.descriptorSize != 32 && layout.descriptorSize != 64) {
		return layout, fmt.Errorf("unsupported ext4 inode or group descriptor layout")
	}
	blockCount := uint64(binary.LittleEndian.Uint32(sb[4:]))
	if incompat&0x80 != 0 {
		blockCount |= uint64(binary.LittleEndian.Uint32(sb[336:])) << 32
	}
	firstBlock := uint64(binary.LittleEndian.Uint32(sb[20:]))
	blocksPerGroup := uint64(binary.LittleEndian.Uint32(sb[32:]))
	if blockCount <= firstBlock || blocksPerGroup == 0 {
		return layout, fmt.Errorf("invalid ext4 block group geometry")
	}
	layout.groupCount = (blockCount-firstBlock-1)/blocksPerGroup + 1
	return layout, nil
}

func guardUninitializedBitmaps(b *cowBackend, layout ext4Layout) error {
	gdtOffset := layout.blockSize
	if layout.blockSize == 1024 {
		gdtOffset *= 2
	}
	for group := uint64(0); group < layout.groupCount; group++ {
		descriptor := make([]byte, layout.descriptorSize)
		if _, err := b.ReadAt(descriptor, gdtOffset+int64(group)*int64(layout.descriptorSize)); err != nil {
			return err
		}
		flags := binary.LittleEndian.Uint16(descriptor[18:])
		for _, bitmap := range []struct {
			flag     uint16
			lo, high int
		}{{2, 0, 32}, {1, 4, 36}} {
			if flags&bitmap.flag == 0 {
				continue
			}
			block := uint64(binary.LittleEndian.Uint32(descriptor[bitmap.lo:]))
			if layout.descriptorSize == 64 {
				block |= uint64(binary.LittleEndian.Uint32(descriptor[bitmap.high:])) << 32
			}
			start := int64(block) * layout.blockSize
			b.blocked = append(b.blocked, diskRange{start, start + layout.blockSize})
		}
	}
	return nil
}

func inject(filesystem *ext4.FileSystem, entry Entry, layout ext4Layout) error {
	name := strings.TrimPrefix(entry.Path, "/")
	parent := path.Dir(name)
	if entry.Directory {
		parent = name
	}
	if err := ensureDirectories(filesystem, parent, entry.UID, entry.GID, layout); err != nil {
		return err
	}
	if !entry.Directory {
		existing, err := lookup(filesystem, name)
		if err != nil {
			return err
		}
		if existing != nil {
			return fmt.Errorf("guest target already exists; refusing to replace it")
		}
		if err := checkWritableDirectory(filesystem, parent, path.Base(name), layout); err != nil {
			return err
		}
		file, err := filesystem.OpenFile(name, os.O_CREATE|os.O_RDWR)
		if err != nil {
			return err
		}
		n, writeErr := file.Write(entry.Data)
		if writeErr == nil && n != len(entry.Data) {
			writeErr = io.ErrShortWrite
		}
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return err
		}
	} else if err := checkDirectoryMetadata(filesystem, name, layout); err != nil {
		return err
	}
	if err := filesystem.Chown(name, entry.UID, entry.GID); err != nil {
		return err
	}
	return filesystem.Chmod(name, entry.Mode)
}

func ensureDirectories(filesystem *ext4.FileSystem, name string, uid, gid int, layout ext4Layout) error {
	if name == "." {
		return nil
	}
	current := ""
	for _, component := range strings.Split(name, "/") {
		current = path.Join(current, component)
		existing, err := lookup(filesystem, current)
		if err != nil {
			return err
		}
		if existing != nil {
			if !existing.IsDir() || existing.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("guest parent %q is not a directory (symlinks are not followed)", current)
			}
			continue
		}
		if err := checkWritableDirectory(filesystem, path.Dir(current), component, layout); err != nil {
			return err
		}
		if err := filesystem.Mkdir(current); err != nil {
			return err
		}
		if err := filesystem.Chown(current, uid, gid); err != nil {
			return err
		}
		if err := filesystem.Chmod(current, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func checkDirectoryMetadata(filesystem *ext4.FileSystem, name string, layout ext4Layout) error {
	info, err := filesystem.Stat(name)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*ext4.StatT)
	if !ok || stat.Ino == 0 {
		return fmt.Errorf("cannot inspect ext4 inode for %q", name)
	}
	raw, err := readExt4Inode(layout, stat.Ino)
	if err != nil {
		return err
	}
	// Inspect the raw inode: go-diskfs omits empty-valued xattrs from GetXattr
	// and rewrites inode records without preserving their inline attributes.
	xattrStart := 128 + int(binary.LittleEndian.Uint16(raw[128:]))
	inlineAttrs := xattrStart+4 <= len(raw) && binary.LittleEndian.Uint32(raw[xattrStart:]) == 0xea020000
	externalAttrs := binary.LittleEndian.Uint32(raw[104:]) != 0 || binary.LittleEndian.Uint16(raw[118:]) != 0
	if inlineAttrs || externalAttrs {
		return fmt.Errorf("cannot modify guest directory %q with extended attributes (including ACLs or security labels)", name)
	}
	return nil
}

func readExt4Inode(layout ext4Layout, number uint32) ([]byte, error) {
	if number == 0 {
		return nil, fmt.Errorf("invalid ext4 inode number")
	}
	group := (number - 1) / layout.inodesPerGroup
	index := (number - 1) % layout.inodesPerGroup
	if uint64(group) >= layout.groupCount {
		return nil, fmt.Errorf("invalid ext4 inode group")
	}
	gdtOffset := layout.blockSize
	if layout.blockSize == 1024 {
		gdtOffset *= 2
	}
	descriptor := make([]byte, layout.descriptorSize)
	if _, err := layout.reader.ReadAt(descriptor, gdtOffset+int64(group)*int64(layout.descriptorSize)); err != nil {
		return nil, err
	}
	tableBlock := uint64(binary.LittleEndian.Uint32(descriptor[8:]))
	if layout.descriptorSize == 64 {
		tableBlock |= uint64(binary.LittleEndian.Uint32(descriptor[40:])) << 32
	}
	raw := make([]byte, layout.inodeSize)
	if _, err := layout.reader.ReadAt(raw, int64(tableBlock)*layout.blockSize+int64(index)*int64(layout.inodeSize)); err != nil {
		return nil, err
	}
	return raw, nil
}

func checkWritableDirectory(filesystem *ext4.FileSystem, name, child string, layout ext4Layout) error {
	if err := checkDirectoryMetadata(filesystem, name, layout); err != nil {
		return err
	}
	info, err := filesystem.Stat(name)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*ext4.StatT)
	if !ok {
		return fmt.Errorf("cannot inspect ext4 directory flags for %q", name)
	}
	// go-diskfs reads indexed directories but rewrites directories linearly.
	// Do not destroy an existing htree when adding an entry.
	if stat.Flags.HashedIndexes || stat.Flags.Immutable || stat.Flags.AppendOnly {
		return fmt.Errorf("cannot add entries to indexed, immutable, or append-only guest directory %q", name)
	}
	entries, err := filesystem.ReadDir(name)
	if err != nil {
		return err
	}
	limit := layout.blockSize
	if layout.checksums {
		limit -= 12
	}
	blocks, used := int64(1), int64(24) // dot and dot-dot entries
	appendName := func(name string) {
		size := int64((8 + len(name) + 3) &^ 3)
		if used+size > limit {
			blocks++
			used = 0
		}
		used += size
	}
	for _, entry := range entries {
		appendName(entry.Name())
	}
	appendName(child)
	// go-diskfs compacts directory entries but does not release surplus extents
	// or account for extent-tree blocks when rewriting the directory inode.
	if blocks*layout.blockSize < info.Size() || stat.Blocks*512 != uint64(info.Size()) {
		return fmt.Errorf("cannot safely rewrite preallocated or sparse guest directory %q", name)
	}
	return nil
}

func lookup(filesystem *ext4.FileSystem, name string) (fs.DirEntry, error) {
	entries, err := filesystem.ReadDir(path.Dir(name))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() == path.Base(name) {
			return entry, nil
		}
	}
	return nil, nil
}
