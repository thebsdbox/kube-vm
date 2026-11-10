package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/vmconfig"
)

func TestInjectFileCommand(t *testing.T) {
	oldDial, oldSocket, oldUID := controlDial, socketPath, uid
	t.Cleanup(func() { controlDial, socketPath, uid = oldDial, oldSocket, oldUID })
	socketPath, uid = filepath.Join(t.TempDir(), "control.sock"), "guest"
	protected := false
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		switch action {
		case "list":
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: uid}}}, nil
		case "protect-memory":
			if payload["uid"] != uid {
				t.Fatalf("wrong protection target: %v", payload)
			}
			protected = true
			return control.Response{OK: true}, nil
		default:
			t.Fatalf("unexpected control action %q", action)
			return control.Response{}, nil
		}
	}
	listener, err := net.Listen("unix", vmconfig.VSockSocketPath(socketPath, uid))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		var header [28]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			done <- err
			return
		}
		path := make([]byte, binary.LittleEndian.Uint16(header[10:]))
		_, err = io.ReadFull(conn, path)
		if err != nil || string(header[:10]) != "\x00\x00KVMFILE1" || string(path) != "/home/ubuntu/token.conf" ||
			binary.LittleEndian.Uint32(header[16:]) != 0o440 ||
			binary.LittleEndian.Uint32(header[20:]) != 1000 ||
			binary.LittleEndian.Uint32(header[24:]) != 1001 {
			done <- fmt.Errorf("incorrect request metadata: %v", err)
			return
		}
		if _, err := conn.Write([]byte{0}); err != nil {
			done <- err
			return
		}
		data := make([]byte, binary.LittleEndian.Uint32(header[12:]))
		if _, err := io.ReadFull(conn, data); err != nil || !bytes.Equal(data, []byte("token\x00data")) {
			done <- fmt.Errorf("incorrect file data: %v", err)
			return
		}
		_, err = conn.Write([]byte{0})
		done <- err
	}()
	cmd := newInjectFileCmd()
	cmd.SetIn(strings.NewReader("token\x00data"))
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"--source", "-", "--mode", "0440", "--guest-uid", "1000", "--guest-gid", "1001", "/home/ubuntu/token.conf"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !protected || !strings.Contains(output.String(), "Memory-only file mounted") || strings.Contains(output.String(), "token\x00data") {
		t.Fatalf("protection=%v output=%q", protected, output.String())
	}
}

func TestInjectFileRejectsInvalidMetadata(t *testing.T) {
	for _, args := range [][]string{
		{"--source", "-", "relative"},
		{"--source", "-", "/"},
		{"--source", "-", "/home/../token"},
		{"--source", "-", "/token\n"},
		{"--source", "-", "--mode", "0600", "/token"},
		{"--source", "-", "--mode", "0000", "/token"},
		{"/token"},
	} {
		cmd := newInjectFileCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

type injectionSource struct {
	io.Reader
	read bool
}

func (s *injectionSource) Read(p []byte) (int, error) {
	s.read = true
	return s.Reader.Read(p)
}

func TestInjectFileFailsBeforeTransfer(t *testing.T) {
	for _, reason := range []string{"protection", "oversize"} {
		t.Run(reason, func(t *testing.T) {
			oldDial, oldSocket, oldUID := controlDial, socketPath, uid
			t.Cleanup(func() { controlDial, socketPath, uid = oldDial, oldSocket, oldUID })
			socketPath, uid = filepath.Join(t.TempDir(), "control.sock"), "guest"
			controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
				if action == "list" {
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: uid}}}, nil
				}
				if action != "protect-memory" {
					t.Fatalf("unexpected action %s", action)
				}
				return control.Response{OK: reason != "protection", Error: "memory protection failed"}, nil
			}
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: vmconfig.VSockSocketPath(socketPath, uid)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			input := &injectionSource{Reader: strings.NewReader(strings.Repeat("x", maxInjectedFile+1))}
			cmd := newInjectFileCmd()
			cmd.SetIn(input)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"--source", "-", "/token"})
			err = cmd.Execute()
			if err == nil {
				t.Fatal("injection did not fail")
			}
			if reason == "protection" && input.read {
				t.Fatal("read secret source before memory protection")
			}
			if reason == "oversize" && !strings.Contains(err.Error(), "exceeds 1 MiB") {
				t.Fatalf("error=%v", err)
			}
			_ = listener.SetDeadline(time.Now().Add(10 * time.Millisecond))
			if conn, err := listener.Accept(); err == nil {
				conn.Close()
				t.Fatal("connected to guest after preflight failure")
			}
		})
	}
}

func TestInjectFileGuestFailure(t *testing.T) {
	for _, phase := range []string{"prepare", "mount"} {
		t.Run(phase, func(t *testing.T) {
			listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "vm.sock"))
			if err != nil {
				t.Fatal(err)
			}

			defer listener.Close()
			done := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				if _, err := io.CopyN(io.Discard, conn, 28+int64(len("/token"))); err != nil {
					done <- err
					return
				}
				if phase == "mount" {
					_, _ = conn.Write([]byte{0})
					_, _ = io.CopyN(io.Discard, conn, 6)
				}
				_, err = conn.Write([]byte("\x01permission denied\n"))
				if err == nil && phase == "prepare" {
					_ = conn.SetReadDeadline(time.Now().Add(time.Second))
					var data [1]byte
					if n, readErr := conn.Read(data[:]); n != 0 || readErr != io.EOF {
						err = fmt.Errorf("host sent payload after rejection: n=%d err=%v", n, readErr)
					}
				}
				done <- err
			}()
			err = injectFile(listener.Addr().String(), "/token", []byte("secret"), 0o400, 0, 0)
			if err == nil || !strings.Contains(err.Error(), "permission denied") {
				t.Fatalf("error=%v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
