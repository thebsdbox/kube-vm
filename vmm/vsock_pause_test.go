//go:build linux && amd64

package vmm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"kube-vm/virtio"
	"kube-vm/virtio/mmio"
	"kube-vm/virtio/virtq"
)

const (
	pauseVSockSlots = 16
	pauseVSockRX    = 0x100
	pauseVSockTX    = 0x300
)

type pauseVSockTransport struct {
	t                   *testing.T
	vm                  *VM
	addr                uint64
	rxIndex, txIndex    int
	hostPort, guestPort uint32
}

func (x *pauseVSockTransport) write(off uint64, value uint32) {
	x.t.Helper()
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], value)
	if _, err := x.vm.mmio.HandleMMIO(x.addr+off, b[:], true); err != nil {
		x.t.Fatal(err)
	}
}

func (x *pauseVSockTransport) packet(op uint16, data []byte) []byte {
	b := make([]byte, 44+len(data))
	binary.LittleEndian.PutUint64(b, 3)
	binary.LittleEndian.PutUint64(b[8:], 2)
	binary.LittleEndian.PutUint32(b[16:], x.guestPort)
	binary.LittleEndian.PutUint32(b[20:], x.hostPort)
	binary.LittleEndian.PutUint32(b[24:], uint32(len(data)))
	binary.LittleEndian.PutUint16(b[28:], 1)
	binary.LittleEndian.PutUint16(b[30:], op)
	binary.LittleEndian.PutUint32(b[36:], 64<<10)
	copy(b[44:], data)
	return b
}

func (x *pauseVSockTransport) queueTX(op uint16, data []byte) {
	x.t.Helper()
	if x.txIndex >= pauseVSockSlots {
		x.t.Fatal("test exhausted TX descriptors")
	}
	release := x.vm.mmio.Quiesce()
	defer release()
	p := x.packet(op, data)
	buffer := 0x10000 + x.txIndex*2048
	copy(x.vm.mem[buffer:], p)
	desc := x.vm.mem[pauseVSockTX+x.txIndex*16:]
	binary.LittleEndian.PutUint64(desc, uint64(buffer))
	binary.LittleEndian.PutUint32(desc[8:], uint32(len(p)))
	binary.LittleEndian.PutUint16(desc[14:], virtq.DescFAvail)
	x.txIndex++
}

func (x *pauseVSockTransport) notifyTX() { x.write(0x50, 1) }

func (x *pauseVSockTransport) next() []byte {
	x.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		release := x.vm.mmio.Quiesce()
		desc := x.vm.mem[pauseVSockRX+x.rxIndex*16:]
		if binary.LittleEndian.Uint16(desc[14:])&virtq.DescFUsed != 0 {
			n := binary.LittleEndian.Uint32(desc[8:])
			if n < 44 || n > 2048 {
				release()
				x.t.Fatalf("invalid VSock RX length %d", n)
			}
			buffer := 0x1000 + x.rxIndex*2048
			p := bytes.Clone(x.vm.mem[buffer : buffer+int(n)])
			x.rxIndex++
			release()
			return p
		}
		release()
		if time.Now().After(deadline) {
			x.t.Fatal("timed out waiting for VSock RX after resume")
		}
		time.Sleep(time.Millisecond)
	}
}

func newPauseVSockTransport(t *testing.T, m *VM, forward bool) (*pauseVSockTransport, *net.UnixConn) {
	t.Helper()
	x := &pauseVSockTransport{t: t, vm: m, guestPort: 9000}
	path := filepath.Join(t.TempDir(), "host.sock")
	cfg := virtio.VSockDevice{GuestCID: 3}
	var listener *net.UnixListener
	var err error
	if forward {
		listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: path})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		cfg.HostForwards = map[uint32]string{9000: path}
		x.hostPort, x.guestPort = 9000, 49152
	} else {
		cfg.Backend, err = virtio.OpenVSOCK(9000, path)
		if err != nil {
			t.Fatal(err)
		}
	}
	m.mmio, err = mmio.NewBus([]virtio.DeviceConfig{cfg}, mmio.Config{MemAt: m.memoryAt})
	if err != nil {
		t.Fatal(err)
	}
	x.addr = m.mmio.Devices()[0].Addr
	clear(m.mem[pauseVSockRX : pauseVSockTX+pauseVSockSlots*16])
	clear(m.mem[0x500:0x510])
	for i := 0; i < pauseVSockSlots; i++ {
		desc := m.mem[pauseVSockRX+i*16:]
		binary.LittleEndian.PutUint64(desc, uint64(0x1000+i*2048))
		binary.LittleEndian.PutUint32(desc[8:], 2048)
		binary.LittleEndian.PutUint16(desc[14:], virtq.DescFAvail|virtq.DescFWrite)
	}
	x.write(0x70, 3)
	x.write(0x24, 1)
	x.write(0x20, uint32(virtio.RequiredFeatures>>32))
	x.write(0x24, 0)
	x.write(0x20, uint32(virtio.RequiredFeatures&0xffffffff))
	x.write(0x70, 11)
	for q, ring := range []uint32{pauseVSockRX, pauseVSockTX} {
		x.write(0x30, uint32(q))
		x.write(0x38, pauseVSockSlots)
		x.write(0x80, ring)
		x.write(0x90, 0x500+uint32(q)*8)
		x.write(0xa0, 0x504+uint32(q)*8)
		x.write(0x44, 1)
	}
	x.write(0x70, 15)
	var peer *net.UnixConn
	if forward {
		x.queueTX(1, nil)
		x.notifyTX()
		_ = listener.SetDeadline(time.Now().Add(3 * time.Second))
		peer, err = listener.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		if p := x.next(); binary.LittleEndian.Uint16(p[30:]) != 2 {
			t.Fatal("host forward did not send a VSock response")
		}
	} else {
		peer, err = net.DialUnix("unix", nil, &net.UnixAddr{Name: path})
		if err != nil {
			t.Fatal(err)
		}
		p := x.next()
		if binary.LittleEndian.Uint16(p[30:]) != 1 {
			t.Fatal("host bridge did not send a VSock request")
		}
		x.hostPort = binary.LittleEndian.Uint32(p[16:])
		x.queueTX(2, nil)
		x.notifyTX()
	}
	t.Cleanup(func() { _ = peer.Close() })
	_ = peer.SetDeadline(time.Now().Add(3 * time.Second))
	return x, peer
}

func TestVSockDiskPausePreservesLiveStreamsAndGatesGuestMemory(t *testing.T) {
	for _, forward := range []bool{false, true} {
		for _, upgrade := range []bool{false, true} {
			name := "bridge"
			if forward {
				name = "host-forward"
			}
			if upgrade {
				name += "/idle-upgrade"
			} else {
				name += "/direct"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv("TMPDIR", t.TempDir())
				m := ramTestVM(t)
				ramPattern(m.mem, 7)
				x, peer := newPauseVSockTransport(t, m, forward)
				if _, err := peer.Write([]byte("before pause")); err != nil {
					t.Fatal(err)
				}
				if p := x.next(); binary.LittleEndian.Uint16(p[30:]) != 5 || string(p[44:]) != "before pause" {
					t.Fatalf("initial VSock payload=%q", p[44:])
				}
				x.queueTX(5, []byte("queued guest payload"))
				if err := m.Pause(PauseOptions{ToDisk: !upgrade, WakeOnNetwork: true}); err != nil {
					t.Fatal(err)
				}
				if upgrade {
					if paused, err := m.SpillPausedRAM(); !paused || err != nil {
						t.Fatalf("VSock disk upgrade=%v err=%v", paused, err)
					}
				}
				assertRAMNonresident(t, m.mem)
				f := m.ramFile
				if _, err := peer.Write([]byte("host payload while spilled")); err != nil {
					t.Fatal(err)
				}
				// Simulate delayed queue notification; the worker must wait for
				// restored RAM before reading descriptors already cached at Ready.
				x.notifyTX()
				_ = peer.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
				var probe [1]byte
				if _, err := peer.Read(probe[:]); err == nil {
					t.Fatal("VSock TX read discarded guest RAM before resume")
				} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
					t.Fatalf("VSock stream disconnected while paused: %v", err)
				}
				if !m.IsPaused() {
					t.Fatal("VSock traffic unexpectedly triggered NIC network wake")
				}
				assertRAMNonresident(t, m.mem)
				if err := m.Pause(PauseOptions{ToDisk: true}); err != nil || m.ramFile != f {
					t.Fatalf("repeated disk pause replaced RAM backup: %v", err)
				}
				if err := m.Resume(); err != nil {
					t.Fatal(err)
				}
				_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
				got := make([]byte, len("queued guest payload"))
				if _, err := io.ReadFull(peer, got); err != nil || string(got) != "queued guest payload" {
					t.Fatalf("VSock TX after restore=%q err=%v", got, err)
				}
				received := false
				for i := 0; i < 2; i++ {
					p := x.next()
					if binary.LittleEndian.Uint16(p[30:]) == 5 {
						received = string(p[44:]) == "host payload while spilled"
					}
				}
				if !received {
					t.Fatal("VSock RX lost the host-owned payload buffered while spilled")
				}
				release := m.mmio.Quiesce()
				want := make([]byte, len(m.mem))
				ramPattern(want, 7)
				intact := bytes.Equal(want[0x20000:], m.mem[0x20000:])
				release()
				if !intact {
					t.Fatal("VSock resume corrupted untouched guest RAM")
				}
			})
		}
	}
}

func TestVSockDiskPauseCloseUnblocksQueuedIO(t *testing.T) {
	m := ramTestVM(t)
	x, peer := newPauseVSockTransport(t, m, false)
	if _, err := peer.Write([]byte("ready")); err != nil {
		t.Fatal(err)
	}
	_ = x.next()
	x.queueTX(5, []byte("pending TX"))
	if err := m.Pause(PauseOptions{ToDisk: true}); err != nil {
		t.Fatal(err)
	}
	f := m.ramFile
	if _, err := peer.Write([]byte("pending RX")); err != nil {
		t.Fatal(err)
	}
	x.notifyTX()
	done := make(chan error, 1)
	go func() { done <- m.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close deadlocked with gated VSock RX/TX workers")
	}
	if m.mem != nil || m.ramFile != nil || m.ramRelease != nil {
		t.Fatal("Close retained VSock guest RAM, RAM file, or gate")
	}
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close leaked paused RAM descriptor: %v", err)
	}
}
