package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"kube-vm/vmconfig"
)

func newVSockCmd() *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:   "vsock <guest-unix-socket>",
		Short: "Forward a local Unix socket to a Unix socket inside a VM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if listen == "" || !filepath.IsAbs(listen) {
				return fmt.Errorf("--listen requires an absolute host Unix socket path")
			}
			if !filepath.IsAbs(args[0]) || len(args[0]) == 0 || len(args[0]) > 4096 {
				return fmt.Errorf("guest Unix socket path must be absolute and at most 4096 bytes")
			}
			target, err := resolveVMUID(socketPath, uid)
			if err != nil {
				return err
			}
			backend := vmconfig.VSockSocketPath(socketPath, target)
			info, err := os.Stat(backend)
			if err != nil {
				return fmt.Errorf("VM %s has no vsock bridge at %s (restart the VM with --vsock <port>, or set Guest vsock proxy port in the web launch form): %w", target, backend, err)
			}
			if info.Mode()&os.ModeSocket == 0 {
				return fmt.Errorf("VM %s vsock bridge %s is not a socket", target, backend)
			}
			ln, err := net.Listen("unix", listen)
			if err != nil {
				return fmt.Errorf("listen %s: %w", listen, err)
			}
			defer ln.Close()
			if err := os.Chmod(listen, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "vsock: listening on %s for VM %s guest %s (client URI: unix://%s)\n", listen, target, args[0], listen)
			go func() {
				<-cmd.Context().Done()
				_ = ln.Close()
			}()
			for {
				conn, err := ln.Accept()
				if err != nil {
					if cmd.Context().Err() != nil {
						return nil
					}
					return fmt.Errorf("accept local connection: %w", err)
				}
				go func() {
					defer conn.Close()
					fmt.Fprintln(cmd.ErrOrStderr(), "vsock: local client connected")
					if err := forwardVSock(conn, backend, args[0]); err != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "vsock: %v\n", err)
					} else {
						fmt.Fprintln(cmd.ErrOrStderr(), "vsock: local connection closed")
					}
				}()
			}
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "absolute path of the host Unix socket to create")
	return cmd
}

func forwardVSock(local net.Conn, backend, guestPath string) error {
	remote, err := net.Dial("unix", backend)
	if err != nil {
		return fmt.Errorf("connect VM vsock bridge %s (is vsock enabled?): %w", backend, err)
	}
	defer remote.Close()
	if err := remote.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return fmt.Errorf("set guest socket handshake deadline: %w", err)
	}
	var length [2]byte
	binary.LittleEndian.PutUint16(length[:], uint16(len(guestPath)))
	if _, err := remote.Write(append(length[:], guestPath...)); err != nil {
		return fmt.Errorf("send guest socket path: %w", err)
	}
	if err := readVSockStatus(remote); err != nil {
		return fmt.Errorf("guest socket handshake for %s (check that guest init listens on ginit.vsock_port and virtio-vsock is available): %w", guestPath, err)
	}
	if err := remote.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear guest socket handshake deadline: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(remote, local)
		_ = remote.(*net.UnixConn).CloseWrite()
		done <- err
	}()
	_, outErr := io.Copy(local, remote)
	if unixConn, ok := local.(*net.UnixConn); ok {
		_ = unixConn.CloseWrite()
	}
	inErr := <-done
	if outErr != nil {
		return outErr
	}
	return inErr
}

func readVSockStatus(remote io.Reader) error {
	var status [1]byte
	if _, err := io.ReadFull(remote, status[:]); err != nil {
		return err
	}
	if status[0] != 0 {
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
	return nil
}
