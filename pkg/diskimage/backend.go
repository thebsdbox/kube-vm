package diskimage

import (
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
}

var _ backend.Storage = (*cowBackend)(nil)

func newBackend(storage *virtio.COWStorage, info fs.FileInfo) (*cowBackend, error) {
	size, err := storage.Size()
	if err != nil {
		return nil, err
	}
	return &cowBackend{
		SectionReader: io.NewSectionReader(storage, 0, size),
		storage:       storage,
		info:          info,
	}, nil
}

func (b *cowBackend) WriteAt(p []byte, off int64) (int, error) {
	return b.storage.WriteAt(p, off)
}

func (b *cowBackend) Stat() (fs.FileInfo, error) { return b.info, nil }
func (b *cowBackend) Close() error               { return b.storage.Sync() }
func (b *cowBackend) Path() string               { return "" }
func (b *cowBackend) Sys() (*os.File, error)     { return nil, backend.ErrNotSuitable }
func (b *cowBackend) Writable() (backend.WritableFile, error) {
	return b, nil
}
