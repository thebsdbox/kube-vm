//go:build linux

package virtio

import (
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func nextForwardPacket(t *testing.T, h *vsockHandler) vsockPacket {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		h.mu.Lock()
		if len(h.pending) > 0 {
			data := h.pending[0]
			h.pending = h.pending[1:]
			h.mu.Unlock()
			p, err := decodeVSock(data)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		h.mu.Unlock()
		select {
		case <-deadline:
			t.Fatal("timed out waiting for vsock host forward packet")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestVSockGuestInitiatedForward(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supervisor.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	handler, err := (VSockDevice{GuestCID: 3, HostForwards: map[uint32]string{5500: path}}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	defer h.Close()
	request := vsockPacket{srcCID: 3, dstCID: 2, srcPort: 49152, dstPort: 5500, op: vsockRequest, bufAlloc: vsockWindow}
	h.handlePacket(request)
	_ = listener.SetDeadline(time.Now().Add(3 * time.Second))
	host, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	response := nextForwardPacket(t, h)
	if response.op != vsockResponse || response.srcPort != 5500 || response.dstPort != 49152 || response.dstCID != 3 {
		t.Fatalf("response: %+v", response)
	}
	request.op, request.data = vsockRW, []byte("guest to host")
	h.handlePacket(request)
	_ = host.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, len(request.data))
	if _, err := io.ReadFull(host, buf); err != nil || string(buf) != string(request.data) {
		t.Fatalf("guest data: %q, %v", buf, err)
	}
	if p := nextForwardPacket(t, h); p.op != vsockCreditUpdate || p.fwdCnt != uint32(len(buf)) {
		t.Fatalf("credit update: %+v", p)
	}
	if _, err := host.Write([]byte("host to guest")); err != nil {
		t.Fatal(err)
	}
	if p := nextForwardPacket(t, h); p.op != vsockRW || string(p.data) != "host to guest" {
		t.Fatalf("host data: %+v", p)
	}
	// A second guest ephemeral port must not alias the first connection.
	request.srcPort, request.op, request.data = 49153, vsockRequest, nil
	h.handlePacket(request)
	second, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if p := nextForwardPacket(t, h); p.op != vsockResponse || p.dstPort != 49153 {
		t.Fatalf("second response: %+v", p)
	}
	request.op = vsockRST
	h.handlePacket(request)
	h.mu.Lock()
	remaining := len(h.conns)
	h.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("reset affected another stream: %d connections remain", remaining)
	}
}

func TestVSockHostForwardDeniesUnmappedPorts(t *testing.T) {
	handler, err := (VSockDevice{GuestCID: 3, HostForwards: map[uint32]string{5500: "/nonexistent/supervisor.sock"}}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	defer h.Close()
	p := vsockPacket{srcCID: 3, dstCID: 2, srcPort: 49152, dstPort: 123, op: vsockRequest}
	h.handlePacket(p)
	if response := nextForwardPacket(t, h); response.op != vsockRST {
		t.Fatalf("unmapped port: %+v", response)
	}
	p.dstPort = 5500
	h.handlePacket(p)
	if response := nextForwardPacket(t, h); response.op != vsockRST {
		t.Fatalf("failed dial: %+v", response)
	}
	p.srcCID = 4
	h.handlePacket(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.pending) != 0 || len(h.conns) != 0 {
		t.Fatal("foreign CID was accepted")
	}
}

func TestVSockHostForwardValidation(t *testing.T) {
	for _, forwards := range []map[uint32]string{
		{0: "/run/host.sock"}, {5500: "relative.sock"},
	} {
		if _, err := (VSockDevice{GuestCID: 3, HostForwards: forwards}).NewHandler(); err == nil {
			t.Fatalf("accepted invalid forwards: %v", forwards)
		}
	}
}

func TestVSockHostForwardConnectionLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	handler, err := (VSockDevice{GuestCID: 3, HostForwards: map[uint32]string{5500: path}}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	defer h.Close()
	for i := uint32(0); i < 256; i++ {
		c := &vsockConn{port: 5500, guestPort: 1024 + i}
		h.conns[c.key()] = c
	}
	h.handlePacket(vsockPacket{srcCID: 3, dstCID: 2, srcPort: 60000, dstPort: 5500, op: vsockRequest})
	h.mu.Lock()
	count := len(h.conns)
	h.mu.Unlock()
	if count != 256 {
		t.Fatalf("connection limit exceeded: %d", count)
	}
	if p := nextForwardPacket(t, h); p.op != vsockRST || p.dstPort != 60000 {
		t.Fatalf("excess stream not refused: %+v", p)
	}
}

func TestVSockGuestInitiatedHostService(t *testing.T) {
	received := make(chan string, 1)
	service := func(conn net.Conn) {
		defer conn.Close()
		data, _ := io.ReadAll(conn)
		received <- string(data)
	}
	handler, err := (VSockDevice{GuestCID: 3, HostServices: map[uint32]VSockService{1025: service}}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	defer h.Close()
	request := vsockPacket{srcCID: 3, dstCID: 2, srcPort: 49152, dstPort: 1025, op: vsockRequest, bufAlloc: vsockWindow}
	h.handlePacket(request)
	if p := nextForwardPacket(t, h); p.op != vsockResponse || p.srcPort != 1025 || p.dstPort != 49152 {
		t.Fatalf("response: %+v", p)
	}
	request.op, request.data = vsockRW, []byte("guest log line\n")
	h.handlePacket(request)
	if p := nextForwardPacket(t, h); p.op != vsockCreditUpdate {
		t.Fatalf("credit update: %+v", p)
	}
	request.op, request.data, request.flags = vsockShutdown, nil, vsockShutdownSend
	h.handlePacket(request)
	select {
	case got := <-received:
		if got != "guest log line\n" {
			t.Fatalf("service received %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("service did not observe guest EOF")
	}
}

func TestVSockHostServiceSeesDeviceClose(t *testing.T) {
	closed := make(chan struct{})
	service := func(conn net.Conn) {
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}
	handler, err := (VSockDevice{GuestCID: 3, HostServices: map[uint32]VSockService{1025: service}}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	h.handlePacket(vsockPacket{srcCID: 3, dstCID: 2, srcPort: 49152, dstPort: 1025, op: vsockRequest, bufAlloc: vsockWindow})
	if p := nextForwardPacket(t, h); p.op != vsockResponse {
		t.Fatalf("response: %+v", p)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("service stream stayed open after device close")
	}
}

func TestVSockHostServiceValidation(t *testing.T) {
	service := func(conn net.Conn) { _ = conn.Close() }
	for _, cfg := range []VSockDevice{
		{GuestCID: 3, HostServices: map[uint32]VSockService{0: service}},
		{GuestCID: 3, HostServices: map[uint32]VSockService{1025: nil}},
		{GuestCID: 3, HostForwards: map[uint32]string{1025: "/run/host.sock"}, HostServices: map[uint32]VSockService{1025: service}},
	} {
		if _, err := cfg.NewHandler(); err == nil {
			t.Fatalf("accepted invalid services: %+v", cfg)
		}
	}
}
