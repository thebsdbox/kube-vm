//go:build !linux

package virtio

import (
	"fmt"
	"net"
)

type VSOCK struct {
	Port uint32
	Path string
}

func (*VSOCK) Accept() (*net.UnixConn, error) {
	return nil, fmt.Errorf("virtio-vsock backend is only supported on linux")
}

func (*VSOCK) Read([]byte) (int, error) {
	return 0, fmt.Errorf("virtio-vsock backend is only supported on linux")
}

func (*VSOCK) Write([]byte) (int, error) {
	return 0, fmt.Errorf("virtio-vsock backend is only supported on linux")
}

func (*VSOCK) Close() error {
	return nil
}

func OpenVSOCK(port uint32, path string) (*VSOCK, error) {
	return nil, fmt.Errorf("virtio-vsock backend is only supported on linux")
}

func vsockServicePipe() (*net.UnixConn, *net.UnixConn, error) {
	return nil, nil, fmt.Errorf("virtio-vsock host services are only supported on linux")
}
