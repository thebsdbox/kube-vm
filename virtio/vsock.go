package virtio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"time"

	"kube-vm/virtio/virtq"
)

const (
	vsockCIDHost       = 2
	vsockRXQ           = 0
	vsockTXQ           = 1
	vsockHeaderSize    = 44
	vsockMaxPayload    = 64 << 10
	vsockChunk         = 1024
	vsockStream        = 1
	vsockRequest       = 1
	vsockResponse      = 2
	vsockRST           = 3
	vsockShutdown      = 4
	vsockRW            = 5
	vsockCreditUpdate  = 6
	vsockCreditRequest = 7
	vsockShutdownRecv  = 1
	vsockShutdownSend  = 2
	vsockWindow        = 64 << 10
)

// VSockDevice configures a virtio-vsock device.
type VSockDevice struct {
	GuestCID uint64
	// Backend optionally accepts host Unix streams targeting a guest port.
	Backend *VSOCK
	// HostForwards permits guest connections to specific host-CID ports only.
	// Values are operator-owned Unix sockets, never paths supplied by the guest.
	HostForwards map[uint32]string
	// HostServices handles guest connections to specific host-CID ports inside
	// this process, without exposing a host socket. Ports must not overlap
	// HostForwards.
	HostServices map[uint32]VSockService
}

// VSockService serves one guest-initiated stream. It owns conn and must close
// it; conn reports EOF when the guest closes the stream or the device stops.
type VSockService func(conn net.Conn)

type vsockPacket struct {
	srcCID, dstCID          uint64
	srcPort, dstPort        uint32
	op                      uint16
	flags, bufAlloc, fwdCnt uint32
	data                    []byte
}

func (p vsockPacket) encode() []byte {
	b := make([]byte, vsockHeaderSize+len(p.data))
	binary.LittleEndian.PutUint64(b[0:], p.srcCID)
	binary.LittleEndian.PutUint64(b[8:], p.dstCID)
	binary.LittleEndian.PutUint32(b[16:], p.srcPort)
	binary.LittleEndian.PutUint32(b[20:], p.dstPort)
	binary.LittleEndian.PutUint32(b[24:], uint32(len(p.data)))
	binary.LittleEndian.PutUint16(b[28:], vsockStream)
	binary.LittleEndian.PutUint16(b[30:], p.op)
	binary.LittleEndian.PutUint32(b[32:], p.flags)
	binary.LittleEndian.PutUint32(b[36:], p.bufAlloc)
	binary.LittleEndian.PutUint32(b[40:], p.fwdCnt)
	copy(b[vsockHeaderSize:], p.data)
	return b
}

func decodeVSock(b []byte) (vsockPacket, error) {
	if len(b) < vsockHeaderSize || len(b) > vsockHeaderSize+vsockMaxPayload {
		return vsockPacket{}, errors.New("invalid vsock packet size")
	}
	p := vsockPacket{
		srcCID: binary.LittleEndian.Uint64(b[0:]), dstCID: binary.LittleEndian.Uint64(b[8:]),
		srcPort: binary.LittleEndian.Uint32(b[16:]), dstPort: binary.LittleEndian.Uint32(b[20:]),
		op: binary.LittleEndian.Uint16(b[30:]), flags: binary.LittleEndian.Uint32(b[32:]),
		bufAlloc: binary.LittleEndian.Uint32(b[36:]), fwdCnt: binary.LittleEndian.Uint32(b[40:]),
		data: b[vsockHeaderSize:],
	}
	if binary.LittleEndian.Uint16(b[28:]) != vsockStream ||
		uint64(binary.LittleEndian.Uint32(b[24:])) != uint64(len(p.data)) ||
		(p.op != vsockRW && len(p.data) != 0) || (p.op == vsockRW && len(p.data) == 0) ||
		p.op < vsockRequest || p.op > vsockCreditRequest ||
		(p.op != vsockShutdown && p.flags != 0) ||
		(p.op == vsockShutdown && p.flags&^uint32(vsockShutdownRecv|vsockShutdownSend) != 0) {
		return vsockPacket{}, errors.New("invalid vsock packet header")
	}
	return p, nil
}

type vsockConn struct {
	conn                                          *net.UnixConn
	port                                          uint32
	guestPort                                     uint32
	ready                                         bool
	peerAlloc, peerFwd, sent, forwarded, received uint32
	sendClosed, recvClosed                        bool
	writeDrained                                  bool
	wake                                          chan struct{}
	writes                                        chan []byte
	writeStop                                     chan struct{}
	done                                          chan struct{}
}

func (c *vsockConn) key() uint64 {
	return uint64(c.port)<<32 | uint64(c.guestPort)
}

type vsockHandler struct {
	cfg      VSockDevice
	stop     chan struct{}
	rxWake   chan struct{}
	mu       sync.Mutex
	conns    map[uint64]*vsockConn
	nextPort uint32
	pending  [][]byte
	wg       sync.WaitGroup
	once     sync.Once
	ctx      context.Context
	cancel   context.CancelFunc
}

func (cfg VSockDevice) NewHandler() (DeviceHandler, error) {
	if cfg.GuestCID <= vsockCIDHost {
		return nil, errors.New("vsock guest CID must be greater than 2")
	}
	if cfg.Backend == nil && len(cfg.HostForwards) == 0 && len(cfg.HostServices) == 0 {
		return nil, errors.New("vsock device backend is nil")
	}
	forwards := make(map[uint32]string, len(cfg.HostForwards))
	for port, path := range cfg.HostForwards {
		if port == 0 || !filepath.IsAbs(path) {
			return nil, errors.New("vsock host forwards require a nonzero port and absolute Unix socket path")
		}
		forwards[port] = path
	}
	services := make(map[uint32]VSockService, len(cfg.HostServices))
	for port, service := range cfg.HostServices {
		if port == 0 || service == nil {
			return nil, errors.New("vsock host services require a nonzero port and handler")
		}
		if _, exists := forwards[port]; exists {
			return nil, fmt.Errorf("vsock host port %d is configured as both a forward and a service", port)
		}
		services[port] = service
	}
	cfg.HostForwards, cfg.HostServices = forwards, services
	ctx, cancel := context.WithCancel(context.Background())
	return &vsockHandler{cfg: cfg, stop: make(chan struct{}), rxWake: make(chan struct{}, 1),
		conns: make(map[uint64]*vsockConn), nextPort: 1023, ctx: ctx, cancel: cancel}, nil
}

func (*vsockHandler) GetType() DeviceID   { return SocketDeviceID }
func (*vsockHandler) GetFeatures() uint64 { return 0 }
func (*vsockHandler) Ready(uint64) error  { return nil }

func (h *vsockHandler) QueueReady(num int, q *virtq.Queue, notify <-chan struct{}) error {
	switch num {
	case vsockRXQ:
		if h.cfg.Backend != nil {
			h.wg.Add(1)
			go func() {
				defer h.wg.Done()
				h.accept()
			}()
		}
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			h.receive(q, notify)
		}()
	case vsockTXQ:
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			for {
				select {
				case <-h.stop:
					return
				case _, ok := <-notify:
					if !ok {
						return
					}
					if err := q.WithAccess(func() error { return h.transmit(q) }); err != nil {
						select {
						case <-h.stop:
							return
						default:
							slog.Error("virtio-vsock transmit failed", "error", err)
							return
						}
					}
				}
			}
		}()
	}
	return nil
}

func (h *vsockHandler) ReadConfig(p []byte, off int) error {
	if off < 0 || off > 8 {
		return fmt.Errorf("invalid vsock config offset %d", off)
	}
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], h.cfg.GuestCID)
	copy(p, b[off:])
	return nil
}

func (h *vsockHandler) Close() error {
	var err error
	h.once.Do(func() {
		close(h.stop)
		h.cancel()
		err = h.cfg.Backend.Close()
		h.mu.Lock()
		for _, c := range h.conns {
			if c.conn != nil {
				_ = c.conn.Close()
			}
		}
		h.mu.Unlock()
	})
	h.wg.Wait()
	return err
}

func (h *vsockHandler) queueLocked(p vsockPacket) {
	p.srcCID, p.dstCID = vsockCIDHost, h.cfg.GuestCID
	h.pending = append(h.pending, p.encode())
	select {
	case h.rxWake <- struct{}{}:
	default:
	}
}

func (h *vsockHandler) reply(c *vsockConn, op uint16, flags uint32, data []byte) {
	h.queueLocked(vsockPacket{srcPort: c.port, dstPort: c.guestPort, op: op,
		flags: flags, bufAlloc: vsockWindow, fwdCnt: c.forwarded, data: data})
}

func (h *vsockHandler) accept() {
	for {
		conn, err := h.cfg.Backend.Accept()
		if err != nil {
			return
		}
		h.mu.Lock()
		select {
		case <-h.stop:
			h.mu.Unlock()
			_ = conn.Close()
			return
		default:
		}
		if len(h.conns) >= 256 {
			h.mu.Unlock()
			_ = conn.Close()
			continue
		}
		var port uint32
		for i := 0; i < 1<<16; i++ {
			h.nextPort++
			if h.nextPort < 1024 {
				h.nextPort = 1024
			}
			if h.conns[uint64(h.nextPort)<<32|uint64(h.cfg.Backend.Port)] == nil {
				port = h.nextPort
				break
			}
		}
		if port == 0 {
			h.mu.Unlock()
			_ = conn.Close()
			continue
		}
		c := &vsockConn{conn: conn, port: port, guestPort: h.cfg.Backend.Port, wake: make(chan struct{}, 1),
			writes: make(chan []byte, vsockWindow/vsockChunk), writeStop: make(chan struct{}), done: make(chan struct{})}
		h.conns[c.key()] = c
		h.reply(c, vsockRequest, 0, nil)
		h.wg.Add(2)
		h.mu.Unlock()
		go func() { defer h.wg.Done(); h.readHost(c) }()
		go func() { defer h.wg.Done(); h.writeHost(c) }()
	}
}

func (h *vsockHandler) remove(c *vsockConn, reset bool) {
	h.mu.Lock()
	if h.conns[c.key()] == c {
		delete(h.conns, c.key())
		close(c.done)
		if reset {
			h.reply(c, vsockRST, 0, nil)
		}
		if c.conn != nil {
			_ = c.conn.Close()
		}
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *vsockHandler) readHost(c *vsockConn) {
	buf := make([]byte, vsockChunk)
	for {
		h.mu.Lock()
		credit := uint32(0)
		if c.ready && !c.sendClosed && h.conns[c.key()] == c {
			used := c.sent - c.peerFwd
			if used < c.peerAlloc {
				credit = c.peerAlloc - used
			}
		}
		if credit == 0 && c.ready && !c.sendClosed && h.conns[c.key()] == c {
			h.reply(c, vsockCreditRequest, 0, nil)
		}
		done := h.conns[c.key()] != c || c.sendClosed
		h.mu.Unlock()
		if done {
			return
		}
		if credit == 0 {
			select {
			case <-c.wake:
				continue
			case <-c.done:
				return
			case <-h.stop:
				return
			}
		}
		if credit > vsockChunk {
			credit = vsockChunk
		}
		n, err := c.conn.Read(buf[:credit])
		if n > 0 {
			h.mu.Lock()
			if h.conns[c.key()] == c {
				c.sent += uint32(n)
				h.reply(c, vsockRW, 0, append([]byte(nil), buf[:n]...))
			}
			h.mu.Unlock()
		}
		if err != nil {
			h.mu.Lock()
			if h.conns[c.key()] == c {
				c.sendClosed = true
				h.reply(c, vsockShutdown, vsockShutdownSend, nil)
				if c.writeDrained {
					h.mu.Unlock()
					h.remove(c, true)
					return
				}
			}
			h.mu.Unlock()
			return
		}
	}
}

func (h *vsockHandler) writeHost(c *vsockConn) {
	for {
		select {
		case <-h.stop:
			return
		case <-c.done:
			return
		case <-c.writeStop:
			for len(c.writes) > 0 {
				if !h.writeHostData(c, <-c.writes) {
					return
				}
			}
			_ = c.conn.CloseWrite()
			h.mu.Lock()
			c.writeDrained = true
			done := c.sendClosed && h.conns[c.key()] == c
			h.mu.Unlock()
			if done {
				h.remove(c, true)
			}
			return
		case data := <-c.writes:
			if !h.writeHostData(c, data) {
				return
			}
		}
	}
}

func (h *vsockHandler) writeHostData(c *vsockConn, data []byte) bool {
	if _, err := c.conn.Write(data); err != nil {
		h.remove(c, true)
		return false
	}
	h.mu.Lock()
	if h.conns[c.key()] == c {
		c.forwarded += uint32(len(data))
		h.reply(c, vsockCreditUpdate, 0, nil)
	}
	h.mu.Unlock()
	return true
}

func (h *vsockHandler) transmit(q *virtq.Queue) error {
	for {
		c, err := q.Next()
		if err != nil {
			return err
		}
		if c == nil {
			return nil
		}
		buf := make([]byte, 0, vsockHeaderSize+vsockChunk)
		valid := true
		for i, d := range c.Desc {
			if d.IsWO() {
				valid = false
				continue
			}
			part, err := c.Buf(i)
			if err != nil {
				return err
			}
			if len(part) > vsockHeaderSize+vsockMaxPayload-len(buf) {
				valid = false
				break
			}
			buf = append(buf, part...)
		}
		if valid {
			if p, err := decodeVSock(buf); err == nil {
				h.handlePacket(p)
			}
		}
		if err := c.Release(0); err != nil {
			return err
		}
	}
}

func (h *vsockHandler) handlePacket(p vsockPacket) {
	if p.srcCID != h.cfg.GuestCID || p.dstCID != vsockCIDHost || p.srcPort == 0 || p.dstPort == 0 {
		return
	}
	h.mu.Lock()
	select {
	case <-h.stop:
		h.mu.Unlock()
		return
	default:
	}
	key := uint64(p.dstPort)<<32 | uint64(p.srcPort)
	c := h.conns[key]
	if c == nil && p.op == vsockRequest {
		if dial := h.hostDialer(p.dstPort); dial != nil && len(h.conns) < 256 {
			c = &vsockConn{port: p.dstPort, guestPort: p.srcPort, peerAlloc: p.bufAlloc,
				peerFwd: p.fwdCnt, wake: make(chan struct{}, 1), writes: make(chan []byte, vsockWindow/vsockChunk),
				writeStop: make(chan struct{}), done: make(chan struct{})}
			// A new stream has not sent any data, so its forwarded count must be zero.
			if p.fwdCnt == 0 {
				h.conns[key] = c
				h.wg.Add(1)
				go func() { defer h.wg.Done(); h.connectGuest(c, dial) }()
				h.mu.Unlock()
				return
			}
			c = nil
		}
	}
	if c == nil {
		if p.op != vsockRST {
			h.queueLocked(vsockPacket{srcPort: p.dstPort, dstPort: p.srcPort, op: vsockRST})
		}
		h.mu.Unlock()
		return
	}
	if p.op == vsockRST {
		h.mu.Unlock()
		h.remove(c, false)
		return
	}
	if c.conn == nil {
		h.mu.Unlock()
		h.remove(c, true)
		return
	}
	if p.op == vsockRequest || (!c.ready && p.op != vsockResponse) {
		h.mu.Unlock()
		h.remove(c, true)
		return
	}
	c.peerAlloc, c.peerFwd = p.bufAlloc, p.fwdCnt
	if int32(c.sent-c.peerFwd) < 0 {
		h.mu.Unlock()
		h.remove(c, true)
		return
	}
	if p.op == vsockResponse {
		if c.ready {
			h.mu.Unlock()
			h.remove(c, true)
			return
		}
		c.ready = true
	}
	if p.op == vsockRW {
		if c.recvClosed || c.received-c.forwarded+uint32(len(p.data)) > vsockWindow {
			h.mu.Unlock()
			h.remove(c, true)
			return
		}
		c.received += uint32(len(p.data))
		select {
		case c.writes <- append([]byte(nil), p.data...):
		default:
			h.mu.Unlock()
			h.remove(c, true)
			return
		}
	}
	if p.op == vsockShutdown {
		if p.flags&vsockShutdownSend != 0 {
			if !c.recvClosed {
				c.recvClosed = true
				close(c.writeStop)
			}
		}
		if p.flags&vsockShutdownRecv != 0 {
			c.sendClosed = true
			_ = c.conn.CloseRead()
		}
		if c.writeDrained && c.sendClosed {
			h.mu.Unlock()
			h.remove(c, true)
			return
		}
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
	h.mu.Unlock()
}

type vsockHostDialer func(context.Context) (*net.UnixConn, error)

// hostDialer returns how to reach the host endpoint for a guest-initiated
// stream to port, or nil when the port is not exposed to the guest.
func (h *vsockHandler) hostDialer(port uint32) vsockHostDialer {
	if path, ok := h.cfg.HostForwards[port]; ok {
		return func(ctx context.Context) (*net.UnixConn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
			if err != nil {
				slog.Warn("virtio-vsock host forward connect failed", "port", port, "path", path, "error", err)
				return nil, err
			}
			return conn.(*net.UnixConn), nil
		}
	}
	if service, ok := h.cfg.HostServices[port]; ok {
		return func(context.Context) (*net.UnixConn, error) {
			local, remote, err := vsockServicePipe()
			if err != nil {
				slog.Warn("virtio-vsock host service connect failed", "port", port, "error", err)
				return nil, err
			}
			go service(remote)
			return local, nil
		}
	}
	return nil
}

func (h *vsockHandler) connectGuest(c *vsockConn, dial vsockHostDialer) {
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Second)
	defer cancel()
	conn, err := dial(ctx)
	if err != nil {
		h.remove(c, true)
		return
	}
	h.mu.Lock()
	if h.conns[c.key()] != c || h.ctx.Err() != nil {
		h.mu.Unlock()
		_ = conn.Close()
		return
	}
	c.conn = conn
	c.ready = true
	h.reply(c, vsockResponse, 0, nil)
	h.wg.Add(2)
	h.mu.Unlock()
	go func() { defer h.wg.Done(); h.readHost(c) }()
	go func() { defer h.wg.Done(); h.writeHost(c) }()
}

func (h *vsockHandler) receive(q *virtq.Queue, notify <-chan struct{}) {
	for {
		select {
		case <-h.stop:
			return
		case _, ok := <-notify:
			if !ok {
				return
			}
		case <-h.rxWake:
		}
		for {
			sent := false
			err := q.WithAccess(func() error {
				h.mu.Lock()
				defer h.mu.Unlock()
				if len(h.pending) == 0 {
					return nil
				}
				c, err := q.Next()
				if err != nil || c == nil {
					return err
				}
				capacity := 0
				for _, d := range c.Desc {
					if d.IsWO() {
						capacity += int(d.Len)
					}
				}
				if capacity < len(h.pending[0]) {
					sent = true
					return c.Release(0)
				}
				n, err := copyChain(c, h.pending[0])
				if err != nil {
					return err
				}
				if err := c.Release(n); err != nil {
					return err
				}
				h.pending[0] = nil
				h.pending = h.pending[1:]
				sent = true
				return nil
			})
			if err != nil {
				select {
				case <-h.stop:
					return
				default:
					slog.Error("virtio-vsock receive failed", "error", err)
					return
				}
			}
			if !sent {
				break
			}
		}
	}
}

func copyChain(c *virtq.Chain, data []byte) (int, error) {
	written := 0
	for i, d := range c.Desc {
		if !d.IsWO() {
			continue
		}
		buf, err := c.Buf(i)
		if err != nil {
			return written, err
		}
		n := copy(buf, data)
		written += n
		data = data[n:]
		if len(data) == 0 {
			return written, nil
		}
	}
	return written, io.ErrShortWrite
}
