package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/vmconfig"
)

type safeVSockLog struct {
	sync.Mutex
	bytes.Buffer
}

func (l *safeVSockLog) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	return l.Buffer.Write(p)
}

func (l *safeVSockLog) String() string {
	l.Lock()
	defer l.Unlock()
	return l.Buffer.String()
}

func TestVSockLogsListenerAndConnections(t *testing.T) {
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
	backend, err := net.Listen("unix", vmconfig.VSockSocketPath(socketPath, uid))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	guestDone := make(chan error, 1)
	go func() {
		conn, err := backend.Accept()
		if err != nil {
			guestDone <- err
			return
		}
		defer conn.Close()
		var length [2]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			guestDone <- err
			return
		}
		path := make([]byte, binary.LittleEndian.Uint16(length[:]))
		if _, err := io.ReadFull(conn, path); err != nil {
			guestDone <- err
			return
		}
		if string(path) != "/run/app.sock" {
			guestDone <- io.ErrUnexpectedEOF
			return
		}
		_, err = conn.Write([]byte{0})
		guestDone <- err
	}()
	listen := filepath.Join(t.TempDir(), "local.sock")
	cmd := newVSockCmd()
	logs := &safeVSockLog{}
	cmd.SetErr(logs)
	cmd.SetArgs([]string{"--listen", listen, "/run/app.sock"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd.SetContext(ctx)
	finished := make(chan error, 1)
	go func() { finished <- cmd.Execute() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if info, err := os.Stat(listen); err == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy did not start: %s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	client, err := net.Dial("unix", listen)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.(*net.UnixConn).CloseWrite()
	if _, err := io.Copy(io.Discard, client); err != nil {
		t.Fatal(err)
	}
	client.Close()
	if err := <-guestDone; err != nil {
		t.Fatal(err)
	}
	for !strings.Contains(logs.String(), "local client connected") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); !strings.Contains(got, "client URI: unix://"+listen) || !strings.Contains(got, "local client connected") {
		t.Fatalf("missing proxy diagnostics: %s", got)
	}
}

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

func TestForwardVSockExplainsFailedHandshake(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "vm.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_, _ = io.CopyN(io.Discard, conn, int64(2+len("/run/app.sock")))
			_ = conn.Close()
		}
	}()
	client, proxy := net.Pipe()
	defer client.Close()
	defer proxy.Close()
	err = forwardVSock(proxy, listener.Addr().String(), "/run/app.sock")
	if err == nil || !strings.Contains(err.Error(), "/run/app.sock") || !strings.Contains(err.Error(), "ginit.vsock_port") {
		t.Fatalf("missing guest handshake guidance: %v", err)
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
