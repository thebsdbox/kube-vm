package main

import (
	"encoding/binary"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestForwardVSock(t *testing.T) {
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
		var length [2]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			done <- err
			return
		}
		path := make([]byte, binary.LittleEndian.Uint16(length[:]))
		if _, err := io.ReadFull(conn, path); err != nil {
			done <- err
			return
		}
		if string(path) != "/run/app.sock" {
			done <- io.ErrUnexpectedEOF
			return
		}
		_, err = conn.Write([]byte("\x00hello"))
		done <- err
	}()
	client, proxy := net.Pipe()
	defer client.Close()
	go func() {
		defer proxy.Close()
		_ = forwardVSock(proxy, listener.Addr().String(), "/run/app.sock")
	}()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "hello" {
		t.Fatalf("got %q", buf)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestVSockRequiresListenPath(t *testing.T) {
	cmd := newVSockCmd()
	cmd.SetArgs([]string{"/run/app.sock"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--listen") {
		t.Fatalf("error = %v", err)
	}
}

func TestStartPassesVSockOptions(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action != "start" || payload["vsock"] != uint32(1024) || payload["vsock-cid"] != uint64(7) {
			t.Fatalf("start request = %s %+v", action, payload)
		}

		return control.Response{OK: true, UID: "vm"}, nil
	}
	cmd := newStartCmd()
	cmd.SetArgs([]string{"--detach", "--vsock", "1024", "--vsock-cid", "7"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateSavePreservesVSockOptions(t *testing.T) {
	oldPort, oldCID := vsockPort, vsockCID
	t.Cleanup(func() { vsockPort, vsockCID = oldPort, oldCID })
	cmd := newTemplateSaveCmd()
	if err := cmd.ParseFlags([]string{"--vsock", "1024", "--vsock-cid", "7"}); err != nil {
		t.Fatal(err)
	}
	payload, err := templatePayloadFromFlags()
	if err != nil {
		t.Fatal(err)
	}
	if payload["vsock"] != uint32(1024) || payload["vsock-cid"] != uint64(7) {
		t.Fatalf("template lost vsock options: %+v", payload)
	}
}

func TestForwardVSockReportsGuestError(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "vm.sock"))
	if err != nil {
		t.Fatal(err)
	}

	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var length [2]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return
		}
		_, _ = io.CopyN(io.Discard, conn, int64(binary.LittleEndian.Uint16(length[:])))
		_, _ = conn.Write([]byte("\x01socket not found\n"))
	}()
	client, proxy := net.Pipe()
	defer client.Close()
	defer proxy.Close()
	if err := forwardVSock(proxy, listener.Addr().String(), "/run/missing.sock"); err == nil || !strings.Contains(err.Error(), "socket not found") {
		t.Fatalf("guest error = %v", err)
	}
}

func TestVSockRejectsDisabledVM(t *testing.T) {
	oldDial, oldSocket, oldUID := controlDial, socketPath, uid
	t.Cleanup(func() { controlDial, socketPath, uid = oldDial, oldSocket, oldUID })
	socketPath = filepath.Join(t.TempDir(), "control.sock")
	uid = "vm"
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		if action != "list" {
			t.Fatalf("unexpected action %s", action)
		}
		return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
	}
	cmd := newVSockCmd()
	cmd.SetArgs([]string{"--listen", filepath.Join(t.TempDir(), "local.sock"), "/run/app.sock"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "no vsock bridge") {
		t.Fatalf("missing bridge error = %v", err)
	}
}
