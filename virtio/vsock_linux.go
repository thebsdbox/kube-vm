//go:build linux

package virtio

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
)

// VSOCK accepts host Unix streams and connects them to a guest vsock port.
type VSOCK struct {
	Port uint32
	Path string

	listener *net.UnixListener
	socket   os.FileInfo
	mu       sync.Mutex
	closed   bool
}

func OpenVSOCK(port uint32, path string) (*VSOCK, error) {
	if port == 0 || path == "" {
		return nil, errors.New("vsock requires a nonzero port and Unix socket path")
	}
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("vsock socket %q already exists", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	info, err := os.Lstat(path)
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	if err != nil {
		_ = l.Close()
		if info != nil {
			_ = os.Remove(path)
		}
		return nil, err
	}
	return &VSOCK{Port: port, Path: path, listener: l, socket: info}, nil
}

func (v *VSOCK) Accept() (*net.UnixConn, error) {
	if v == nil || v.listener == nil {
		return nil, io.ErrClosedPipe
	}
	return v.listener.AcceptUnix()
}

func (*VSOCK) Read([]byte) (int, error)  { return 0, io.ErrClosedPipe }
func (*VSOCK) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func (v *VSOCK) Close() error {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil
	}
	v.closed = true
	if v.listener == nil {
		return nil
	}
	err := v.listener.Close()
	if info, statErr := os.Lstat(v.Path); statErr == nil && os.SameFile(info, v.socket) {
		if removeErr := os.Remove(v.Path); err == nil {
			err = removeErr
		}
	}
	return err
}
