// Package memfile implements the host side of the kube-vm-init KVMFILE1 vsock
// protocol, which mounts a read-only, memory-only file inside a running guest.
//
// The caller must protect the VM memory (control action "protect-memory")
// before injecting, because the guest refuses files while swap is enabled and
// the contents must never reach host or guest disks.
package memfile

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"
)

// MaxSize is the largest file the guest accepts.
const MaxSize = 1 << 20

const magic = "KVMFILE1"

// ValidatePath reports whether path is acceptable to the guest agent.
func ValidatePath(path string) error {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path || len(path) > 4096 || strings.ContainsAny(path, "\x00\n\r") {
		return errors.New("guest path must be a clean absolute file path of at most 4096 bytes")
	}
	return nil
}

// ValidateMode reports whether mode is a nonzero read-only permission set.
func ValidateMode(mode uint32) error {
	if mode == 0 || mode&^0o444 != 0 {
		return errors.New("mode must be a nonzero read-only octal mode (for example 0400 or 0440)")
	}
	return nil
}

// Inject connects to the VM's vsock bridge socket and mounts data at path.
func Inject(ctx context.Context, backend, path string, data []byte, mode, owner, group uint32) error {
	if err := ValidatePath(path); err != nil {
		return err
	}
	if err := ValidateMode(mode); err != nil {
		return err
	}
	if len(data) > MaxSize {
		return errors.New("file exceeds 1 MiB")
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", backend)
	if err != nil {
		return fmt.Errorf("connect VM vsock bridge: %w", err)
	}
	defer conn.Close()
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	// Zero is outside the legacy socket-path length range.
	header := make([]byte, 28, 28+len(path))
	copy(header[2:], magic)
	binary.LittleEndian.PutUint16(header[10:], uint16(len(path)))
	binary.LittleEndian.PutUint32(header[12:], uint32(len(data)))
	binary.LittleEndian.PutUint32(header[16:], mode)
	binary.LittleEndian.PutUint32(header[20:], owner)
	binary.LittleEndian.PutUint32(header[24:], group)
	header = append(header, path...)
	if _, err := conn.Write(header); err != nil {
		return fmt.Errorf("send injection header: %w", err)
	}
	if err := ReadStatus(conn); err != nil {
		return fmt.Errorf("guest rejected injection (requires memory-file support in kube-vm-init): %w", err)
	}
	if _, err := io.Copy(conn, bytes.NewReader(data)); err != nil {
		return fmt.Errorf("send file contents: %w", err)
	}
	if err := ReadStatus(conn); err != nil {
		return fmt.Errorf("mount guest file: %w", err)
	}
	return nil
}

// ReadStatus reads one guest status reply: 0 for success, or 1 followed by a
// newline-terminated error message.
func ReadStatus(remote io.Reader) error {
	var status [1]byte
	if _, err := io.ReadFull(remote, status[:]); err != nil {
		return err
	}
	if status[0] == 0 {
		return nil
	}
	if status[0] != 1 {
		return fmt.Errorf("unexpected guest socket status %d", status[0])
	}
	var message []byte
	for len(message) < 4096 {
		var b [1]byte
		if _, err := io.ReadFull(remote, b[:]); err != nil {
			return fmt.Errorf("read guest socket error: %w", err)
		}
		if b[0] == '\n' {
			return fmt.Errorf("guest socket: %s", message)
		}
		message = append(message, b[0])
	}
	return errors.New("guest socket error exceeds 4096 bytes")
}
