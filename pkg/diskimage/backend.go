package diskimage

import (
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/diskfs/go-diskfs/backend"

	"kube-vm/virtio"
)

// cowBackend exposes the logical disk, never the overlay container or base file.
// Its caller owns the underlying handles.
type cowBackend struct {
	*io.SectionReader
	storage *virtio.COWStorage
	info    fs.FileInfo
	blocked []diskRange
}

type diskRange struct {
	start, end int64
}

type guardedReader struct{ backend *cowBackend }

func (r guardedReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.backend.checkAccess(off, len(p)); err != nil {
		return 0, err
	}
	return r.backend.storage.ReadAt(p, off)
}

var _ backend.Storage = (*cowBackend)(nil)

func newBackend(storage *virtio.COWStorage, info fs.FileInfo) (*cowBackend, error) {
	size, err := storage.Size()
	if err != nil {
		return nil, err
	}
	b := &cowBackend{storage: storage, info: info}
	b.SectionReader = io.NewSectionReader(guardedReader{b}, 0, size)
	return b, nil
}

func (b *cowBackend) WriteAt(p []byte, off int64) (int, error) {
	if err := b.checkAccess(off, len(p)); err != nil {
		return 0, err
	}
	return b.storage.WriteAt(p, off)
}

func (b *cowBackend) checkAccess(off int64, size int) error {
	for _, block := range b.blocked {
		if size > 0 && off < block.end && off+int64(size) > block.start {
			return fmt.Errorf("allocation requires an uninitialized ext4 bitmap; provisioning cannot safely use this block group")
		}
	}
	return nil
}

func (b *cowBackend) Stat() (fs.FileInfo, error) { return b.info, nil }
func (b *cowBackend) Close() error               { return b.storage.Sync() }
func (b *cowBackend) Path() string               { return "" }
func (b *cowBackend) Sys() (*os.File, error)     { return nil, backend.ErrNotSuitable }
func (b *cowBackend) Writable() (backend.WritableFile, error) {
	return b, nil
}
