//go:build linux

package virtio

import (
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"kube-vm/virtio/virtq"
)

func TestVSockDeviceNewHandlerRejectsReservedCID(t *testing.T) {
	if _, err := (VSockDevice{GuestCID: 2, Backend: &VSOCK{}}).NewHandler(); err == nil {
		t.Fatal("expected reserved guest CID to be rejected")
	}
}

func TestVSockDeviceReadConfig(t *testing.T) {
	h, err := (VSockDevice{GuestCID: 0x1122334455667788, Backend: &VSOCK{}}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 8)
	if err := h.ReadConfig(buf, 0); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint64(buf); got != 0x1122334455667788 {
		t.Fatalf("guest CID mismatch: got %#x", got)
	}
}

func TestVSockPacketValidation(t *testing.T) {
	p := vsockPacket{srcCID: 3, dstCID: 2, srcPort: 9000, dstPort: 1024,
		op: vsockRW, bufAlloc: 65536, fwdCnt: 7, data: []byte("hello")}
	b := p.encode()
	if len(b) != 49 {
		t.Fatalf("header size: %d", len(b))
	}
	got, err := decodeVSock(b)
	if err != nil || got.srcCID != 3 || got.dstCID != 2 || string(got.data) != "hello" || got.fwdCnt != 7 {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	for _, change := range []func([]byte){
		func(b []byte) { binary.LittleEndian.PutUint32(b[24:], 65536) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[28:], 0) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[30:], vsockRST) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[32:], 8) },
	} {
		bad := append([]byte(nil), b...)
		change(bad)
		if _, err := decodeVSock(bad); err == nil {
			t.Fatalf("accepted malformed packet %x", bad)
		}
	}
	if _, err := decodeVSock(make([]byte, vsockHeaderSize+vsockMaxPayload+1)); err == nil {
		t.Fatal("accepted oversized packet")
	}
}

func TestVSockUnixBridge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.sock")
	backend, err := OpenVSOCK(9000, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenVSOCK(9000, path); err == nil {
		t.Fatal("overwrote existing socket")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket permissions: %v %v", info, err)
	}
	handler, err := (VSockDevice{GuestCID: 3, Backend: backend}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	defer h.Close()
	const slots = 16
	rxMem, txMem := make([][]byte, slots), make([][]byte, slots)
	rxRing, txRing := make([]virtq.Desc, slots), make([]virtq.Desc, slots)
	for i := 0; i < slots; i++ {
		rxMem[i], txMem[i] = make([]byte, 2048), make([]byte, 2048)
	}
	var gate sync.Mutex
	makeQ := func(ring []virtq.Desc, mem [][]byte) *virtq.Queue {
		return virtq.New(ring, nil, nil, virtq.Config{MemAt: func(addr uint64, n int) ([]byte, error) {
			if int(addr) >= len(mem) || n > len(mem[addr]) {
				return nil, errors.New("bad guest memory")
			}
			return mem[addr][:n], nil
		}, BeginAccess: func() func() { gate.Lock(); return gate.Unlock }})
	}
	rxNotify, txNotify := make(chan struct{}, 1), make(chan struct{}, 1)
	if err := h.QueueReady(vsockRXQ, makeQ(rxRing, rxMem), rxNotify); err != nil {
		t.Fatal(err)
	}
	if err := h.QueueReady(vsockTXQ, makeQ(txRing, txMem), txNotify); err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	rxIndex, txIndex := 0, 0
	next := func() vsockPacket {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			gate.Lock()
			if rxRing[rxIndex].Flags&virtq.DescFUsed != 0 {
				size := int(rxRing[rxIndex].Len)
				p, err := decodeVSock(rxMem[rxIndex][:size])
				gate.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				rxIndex++
				return p
			}
			gate.Unlock()
			select {
			case <-deadline:
				t.Fatal("timed out waiting for vsock RX")
			case <-time.After(time.Millisecond):
			}
		}
	}
	send := func(p vsockPacket) {
		t.Helper()
		data := p.encode()
		gate.Lock()
		copy(txMem[txIndex], data)
		txRing[txIndex] = virtq.Desc{Addr: uint64(txIndex), Len: uint32(len(data)), Flags: virtq.DescFAvail}
		txIndex++
		gate.Unlock()
		txNotify <- struct{}{}
	}
	deadline := time.After(3 * time.Second)
	for {
		h.mu.Lock()
		queued := len(h.pending)
		h.mu.Unlock()
		if queued > 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("no request queued without RX descriptor")
		case <-time.After(time.Millisecond):
		}
	}
	gate.Lock()
	for i := range rxRing {
		rxRing[i] = virtq.Desc{Addr: uint64(i), Len: 2048, Flags: virtq.DescFAvail | virtq.DescFWrite}
	}
	gate.Unlock()
	rxNotify <- struct{}{}
	request := next()
	if request.op != vsockRequest || request.srcCID != 2 || request.dstCID != 3 || request.dstPort != 9000 {
		t.Fatalf("request: %+v", request)
	}
	guest := vsockPacket{srcCID: 3, dstCID: 2, srcPort: 9000, dstPort: request.srcPort, bufAlloc: vsockWindow}
	guest.op = vsockResponse
	send(guest)
	_, err = client.Write([]byte("host data"))
	if err != nil {
		t.Fatal(err)
	}
	data := next()
	if data.op != vsockRW || string(data.data) != "host data" {
		t.Fatalf("host RW: %+v", data)
	}
	guest.op, guest.data = vsockRW, []byte("guest data")
	send(guest)
	buf := make([]byte, 10)
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := client.Read(buf); err != nil || string(buf) != "guest data" {
		t.Fatalf("guest RW: %q, %v", buf, err)
	}
	credit := next()
	if credit.op != vsockCreditUpdate || credit.fwdCnt != uint32(len(buf)) {
		t.Fatalf("credit update: %+v", credit)
	}
	_ = client.Close()
	shutdown := next()
	if shutdown.op != vsockShutdown || shutdown.flags != vsockShutdownSend {
		t.Fatalf("shutdown: %+v", shutdown)
	}
	guest.op, guest.data, guest.flags = vsockShutdown, nil, vsockShutdownSend
	send(guest)
	rst := next()
	if rst.op != vsockRST {
		t.Fatalf("reset: %+v", rst)
	}
	second, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	request2 := next()
	if request2.op != vsockRequest || request2.srcPort == request.srcPort {
		t.Fatalf("second connection: %+v", request2)
	}
	guest.op, guest.flags, guest.dstPort, guest.bufAlloc = vsockResponse, 0, request2.srcPort, 3
	send(guest)
	_, err = second.Write([]byte("second"))
	if err != nil {
		t.Fatal(err)
	}
	if data := next(); data.op != vsockRW || string(data.data) != "sec" || data.srcPort != request2.srcPort {
		t.Fatalf("second RW: %+v", data)
	}
	if credit := next(); credit.op != vsockCreditRequest {
		t.Fatalf("expected credit request: %+v", credit)
	}
	guest.op, guest.fwdCnt = vsockCreditUpdate, 3
	send(guest)
	if data := next(); data.op != vsockRW || string(data.data) != "ond" {
		t.Fatalf("credit-limited RW: %+v", data)
	}
	guest.op = vsockRST
	send(guest)
}

func TestVSockClosePreservesReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "socket")
	backend, err := OpenVSOCK(123, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "unrelated" {
		t.Fatalf("deleted replacement: %q, %v", data, err)
	}
}

func TestVSockClosePreservesReplacementSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "socket")
	backend, err := OpenVSOCK(1024, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replacement, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("closed another listener's socket: %v", err)
	}
	_ = client.Close()
}

func TestVSockHandlerCloseUnblocksWithoutGuestBuffers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.sock")
	backend, err := OpenVSOCK(1024, path)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := (VSockDevice{GuestCID: 3, Backend: backend}).NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*vsockHandler)
	notify := make(chan struct{})
	if err := h.QueueReady(vsockRXQ, virtq.New(nil, nil, nil, virtq.Config{}), notify); err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.After(3 * time.Second)
	for {
		h.mu.Lock()
		pending := len(h.pending)
		h.mu.Unlock()
		if pending != 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("accept did not queue request")
		case <-time.After(time.Millisecond):
		}
	}
	done := make(chan struct{})
	go func() { _ = h.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close blocked with pending RX and host connection")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("Close left socket: %v", err)
	}
}
