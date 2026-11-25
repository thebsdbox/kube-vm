package virtio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kube-vm/virtio/virtq"
)

// NetDevice configures a virtio network device.
type NetDevice struct {
	// Backend is the host networking backend, such as a TAP device.
	Backend io.ReadWriteCloser
	// MAC is an optional guest MAC address; empty leaves selection to the guest.
	MAC string
}

// NetworkConfig describes one guest network interface and its host backend.
// An empty TAP name with NAT disabled leaves the interface disconnected.
type NetworkConfig struct {
	Tap    string `json:"tap"`
	NAT    bool   `json:"nat"`
	Vhost  bool   `json:"vhost"`
	MAC    string `json:"mac,omitempty"`
	Switch bool   `json:"switch,omitempty"`
}

type netHandler struct {
	cfg NetDevice
	mac net.HardwareAddr

	rxQ *virtq.Queue
	txQ *virtq.Queue

	wg sync.WaitGroup

	stopCh   chan struct{}
	stopOnce sync.Once

	hdrLen          int32
	networkActivity func() func()
}

// SetNetworkActivity installs a nonblocking host receive notification before
// queues start. The returned completion keeps a gated packet marked pending.
func (h *netHandler) SetNetworkActivity(begin func() func()) {
	h.networkActivity = begin
}

const (
	netRxQ = 0
	netTxQ = 1

	virtioNetHdrLen = 10
	maxPacketLen    = 64 << 10
	netFMAC         = 1 << 5
)

// ParseMAC validates an optional Ethernet unicast address.
func ParseMAC(value string) (net.HardwareAddr, error) {
	if value == "" {
		return nil, nil
	}
	mac, err := net.ParseMAC(strings.TrimSpace(value))
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac[0]|mac[1]|mac[2]|mac[3]|mac[4]|mac[5] == 0 {
		return nil, fmt.Errorf("invalid unicast Ethernet MAC address %q", value)
	}
	return mac, nil
}

func (cfg NetDevice) NewHandler() (DeviceHandler, error) {
	if cfg.Backend == nil {
		return nil, errors.New("net device backend is nil")
	}
	mac, err := ParseMAC(cfg.MAC)
	if err != nil {
		return nil, err
	}
	return &netHandler{cfg: cfg, mac: mac, stopCh: make(chan struct{}), hdrLen: virtioNetHdrLen}, nil
}

func (*netHandler) GetType() DeviceID {
	return NetworkDeviceID
}

func (h *netHandler) GetFeatures() uint64 {
	if h.mac != nil {
		return netFMAC
	}
	return 0
}

func (*netHandler) Ready(negotiatedFeatures uint64) error {
	return nil
}

func (h *netHandler) QueueReady(num int, q *virtq.Queue, notify <-chan struct{}) error {
	switch num {
	case netRxQ:
		h.rxQ = q
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			if err := h.handleRx(); err != nil && !errors.Is(err, io.EOF) {
				slog.Error("virtio-net receive loop stopped", "error", err)
			}
		}()

	case netTxQ:
		h.txQ = q
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			for {
				select {
				case <-h.stopCh:
					return
				case _, ok := <-notify:
					if !ok {
						return
					}
					if err := h.handleTx(q); err != nil {
						slog.Error("virtio-net transmit failed", "error", err)
					}
				}
			}
		}()
	}

	return nil
}

func (h *netHandler) ReadConfig(p []byte, off int) error {
	if off < 0 {
		return fmt.Errorf("invalid net config offset %d", off)
	}
	if h.mac != nil && off < len(h.mac) {
		copy(p, h.mac[off:])
	}
	return nil
}

func (h *netHandler) Close() error {
	h.stopOnce.Do(func() {
		close(h.stopCh)
	})
	err := h.cfg.Backend.Close()
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		slog.Warn("virtio-net close timed out waiting for queue workers")
	}
	return err
}

func (h *netHandler) handleRx() error {
	buf := make([]byte, maxPacketLen)

	for {
		n, err := h.cfg.Backend.Read(buf)
		if err != nil {
			return err
		}

		if h.rxQ == nil {
			continue
		}

		var complete func()
		if h.networkActivity != nil {
			complete = h.networkActivity()
		}
		err = h.rxQ.WithAccess(func() error { return h.receivePacket(buf[:n]) })
		if complete != nil {
			complete()
		}
		if err != nil {
			return err
		}
	}
}

func (h *netHandler) receivePacket(buf []byte) error {
	c, err := h.rxQ.Next()
	if err != nil {
		return err
	}

	if c == nil {
		// No guest RX buffer available, so drop this packet.
		return nil
	}

	hdrLen := int(atomic.LoadInt32(&h.hdrLen))
	if hdrLen < virtioNetHdrLen || hdrLen > virtioNetHdrLen+4 {
		hdrLen = virtioNetHdrLen
	}
	if rxWritableCapacity(c) < hdrLen+len(buf) {
		return c.Release(0)
	}

	logDHCPFrame("rx", buf)

	written, err := writeRxPacket(c, buf, hdrLen)
	if err != nil {
		return err
	}

	return c.Release(written)
}

func writeRxPacket(c *virtq.Chain, pkt []byte, hdrLen int) (int, error) {
	hdr := make([]byte, hdrLen)

	written := 0
	needHdr := hdrLen

	for i, d := range c.Desc {
		if !d.IsWO() {
			continue
		}

		buf, err := c.Buf(i)
		if err != nil {
			return 0, err
		}

		if needHdr > 0 {
			n := copy(buf, hdr[hdrLen-needHdr:])
			buf = buf[n:]
			needHdr -= n
			written += n
		}

		if needHdr == 0 && len(pkt) > 0 && len(buf) > 0 {
			n := copy(buf, pkt)
			pkt = pkt[n:]
			written += n
		}

		if needHdr == 0 && len(pkt) == 0 {
			break
		}
	}

	if needHdr > 0 {
		return 0, nil
	}

	return written, nil
}

func rxWritableCapacity(c *virtq.Chain) int {
	cap := 0

	for i, d := range c.Desc {
		if !d.IsWO() {
			continue
		}

		buf, err := c.Buf(i)
		if err != nil {
			continue
		}

		cap += len(buf)
	}

	return cap
}

func (h *netHandler) handleTx(q *virtq.Queue) error {
	return q.WithAccess(func() error { return h.drainTx(q) })
}

func (h *netHandler) SnapshotHandlerState() []byte {
	return []byte{byte(atomic.LoadInt32(&h.hdrLen))}
}

func (h *netHandler) ValidateHandlerState(state []byte) error {
	if len(state) != 1 || (state[0] != 10 && state[0] != 12 && state[0] != 14) {
		return errors.New("invalid network snapshot header length")
	}
	return nil
}

func (h *netHandler) RestoreHandlerState(state []byte) error {
	if err := h.ValidateHandlerState(state); err != nil {
		return err
	}
	atomic.StoreInt32(&h.hdrLen, int32(state[0]))
	return nil
}

func (h *netHandler) drainTx(q *virtq.Queue) error {
	for {
		c, err := q.Next()
		if err != nil {
			return err
		}

		if c == nil {
			return nil
		}

		frame, hdrLen, err := readTxPacket(c)
		if err != nil {
			return err
		}
		if hdrLen == virtioNetHdrLen || hdrLen == virtioNetHdrLen+2 || hdrLen == virtioNetHdrLen+4 {
			atomic.StoreInt32(&h.hdrLen, int32(hdrLen))
		}

		if len(frame) > 0 {
			logDHCPFrame("tx", frame)
			if _, err := h.cfg.Backend.Write(frame); err != nil {
				return err
			}
		}

		if err := c.Release(0); err != nil {
			return err
		}
	}
}

func readTxPacket(c *virtq.Chain) ([]byte, int, error) {
	buf := make([]byte, 0, maxPacketLen)

	for i, d := range c.Desc {
		if d.IsWO() {
			continue
		}

		part, err := c.Buf(i)
		if err != nil {
			return nil, 0, err
		}

		buf = append(buf, part...)
	}

	if len(buf) < virtioNetHdrLen {
		return nil, virtioNetHdrLen, nil
	}

	hdrLen := detectTxHeaderLen(buf)
	if len(buf) < hdrLen {
		return nil, hdrLen, nil
	}
	return buf[hdrLen:], hdrLen, nil
}

func detectTxHeaderLen(buf []byte) int {
	candidates := []int{virtioNetHdrLen, virtioNetHdrLen + 2, virtioNetHdrLen + 4}
	bestLen := virtioNetHdrLen
	bestScore := -1
	for _, off := range candidates {
		score := ethernetScoreAt(buf, off)
		if score > bestScore {
			bestScore = score
			bestLen = off
		}
	}
	return bestLen
}

func looksLikeEthernetFrame(f []byte) bool {
	if len(f) < 14 {
		return false
	}
	ethType := binary.BigEndian.Uint16(f[12:14])
	if ethType >= 0x0600 {
		return true
	}
	return false
}

func ethernetScoreAt(buf []byte, off int) int {
	if len(buf) < off+14 {
		return -1000
	}
	f := buf[off:]
	score := 0
	if looksLikeEthernetFrame(f) {
		score += 1
	}
	ethType := binary.BigEndian.Uint16(f[12:14])
	switch ethType {
	case 0x0800, 0x0806, 0x86dd:
		score += 100
	default:
		if ethType >= 0x0600 {
			score += 2
		}
	}
	if len(f) >= 6 {
		d0, d1 := f[0], f[1]
		if d0 == 0xff && d1 == 0xff {
			score += 10
		}
		if d0 == 0x33 && d1 == 0x33 {
			score += 10
		}
		if d0 == 0x00 && d1 == 0x00 {
			score -= 5
		}
	}
	return score
}

// logDHCPFrame records guest DHCP traffic at debug level. The frame is only
// parsed when debug logging is enabled to keep the packet path cheap.
func logDHCPFrame(direction string, frame []byte) {
	if !slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	if msg, ok := dhcpFrameSummary(frame); ok {
		slog.Debug("virtio-net DHCP frame", "direction", direction, "summary", msg)
	}
}

func dhcpFrameSummary(frame []byte) (string, bool) {
	// Ethernet II + IPv4 + UDP minimum header length.
	if len(frame) < 14+20+8 {
		return "", false
	}
	if binary.BigEndian.Uint16(frame[12:14]) != 0x0800 {
		return "", false
	}
	ipStart := 14
	ihl := int(frame[ipStart]&0x0f) * 4
	if ihl < 20 || len(frame) < ipStart+ihl+8 {
		return "", false
	}
	if frame[ipStart+9] != 17 {
		return "", false
	}
	udpStart := ipStart + ihl
	srcPort := binary.BigEndian.Uint16(frame[udpStart : udpStart+2])
	dstPort := binary.BigEndian.Uint16(frame[udpStart+2 : udpStart+4])
	if !((srcPort == 68 && dstPort == 67) || (srcPort == 67 && dstPort == 68)) {
		return "", false
	}
	srcIP := frame[ipStart+12 : ipStart+16]
	dstIP := frame[ipStart+16 : ipStart+20]
	msgType := "unknown"
	payload := frame[udpStart+8:]
	if mt, ok := parseDHCPMessageType(payload); ok {
		msgType = mt
	}
	return fmt.Sprintf("%d.%d.%d.%d:%d -> %d.%d.%d.%d:%d type=%s len=%d",
		srcIP[0], srcIP[1], srcIP[2], srcIP[3], srcPort,
		dstIP[0], dstIP[1], dstIP[2], dstIP[3], dstPort,
		msgType, len(frame)), true
}

func parseDHCPMessageType(payload []byte) (string, bool) {
	if len(payload) < 240 {
		return "", false
	}
	if payload[236] != 99 || payload[237] != 130 || payload[238] != 83 || payload[239] != 99 {
		return "", false
	}
	i := 240
	for i < len(payload) {
		code := payload[i]
		i++
		if code == 0 {
			continue
		}
		if code == 255 {
			break
		}
		if i >= len(payload) {
			break
		}
		l := int(payload[i])
		i++
		if i+l > len(payload) {
			break
		}
		if code == 53 && l >= 1 {
			switch payload[i] {
			case 1:
				return "discover", true
			case 2:
				return "offer", true
			case 3:
				return "request", true
			case 5:
				return "ack", true
			default:
				return fmt.Sprintf("type-%d", payload[i]), true
			}
		}
		i += l
	}
	return "", false
}
