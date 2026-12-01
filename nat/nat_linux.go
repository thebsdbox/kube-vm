//go:build linux

package nat

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"kube-vm/virtio"

	"golang.org/x/sys/unix"
)

type Config struct {
	TapName    string
	SubnetCIDR string
	GatewayIP  string
	GuestIP    string
}

const dhcpLeaseSeconds = 3600

// natSubnetSlots is the number of /30 subnets available in 10.249.0.0/16.
const natSubnetSlots = 256 * 64

// natLockPath serializes subnet allocation across kube-vm processes so
// concurrent VMs never assign the same gateway address to different TAPs.
var natLockPath = "/run/kube-vm/nat.lock"

type backend struct {
	io.ReadWriteCloser
	cleanup []func()
}

func (n *backend) Close() error {
	var firstErr error
	for i := len(n.cleanup) - 1; i >= 0; i-- {
		n.cleanup[i]()
	}
	if n.ReadWriteCloser != nil {
		if err := n.ReadWriteCloser.Close(); err != nil {
			firstErr = err
		}
	}
	return firstErr
}

func OpenBackend(uid string) (io.ReadWriteCloser, Config, error) {
	if uid == "" {
		uid = "vm"
	}
	log := slog.With("component", "nat", "vm", uid)
	if _, err := exec.LookPath("ip"); err != nil {
		return nil, Config{}, fmt.Errorf("nat mode requires ip command: %w", err)
	}
	if _, err := exec.LookPath("iptables"); err != nil {
		return nil, Config{}, fmt.Errorf("nat mode requires iptables command: %w", err)
	}

	tap, tapName, err := virtio.OpenTAP("")
	if err != nil {
		return nil, Config{}, fmt.Errorf("nat tap create: %w", err)
	}
	log = log.With("tap", tapName)
	log.Debug("NAT TAP device created")

	cfg, err := assignSubnet(uid, tapName)
	if err != nil {
		_ = tap.Close()
		return nil, Config{}, err
	}
	cfg.TapName = tapName
	log.Debug("NAT subnet assigned", "subnet", cfg.SubnetCIDR)
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0o644); err != nil {
		_ = tap.Close()
		return nil, Config{}, fmt.Errorf("nat enable ip_forward: %w", err)
	}

	forwardIn := []string{"-A", "FORWARD", "-i", tapName, "-j", "ACCEPT"}
	forwardOut := []string{"-A", "FORWARD", "-o", tapName, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"}
	// Only masquerade guest traffic leaving through other interfaces. Without
	// "! -o", host-originated DHCP replies from the gateway address would be
	// NAT-tracked against this TAP and dropped (EPERM) if the same tuple is
	// later seen on another TAP. It also keeps each VM's rule unique so
	// concurrent cleanups cannot delete another VM's rule.
	masq := []string{"-t", "nat", "-A", "POSTROUTING", "-s", cfg.SubnetCIDR, "!", "-o", tapName, "-j", "MASQUERADE"}
	dhcpIn := []string{"-A", "INPUT", "-i", tapName, "-p", "udp", "--sport", "68", "--dport", "67", "-j", "ACCEPT"}
	dhcpOut := []string{"-A", "OUTPUT", "-o", tapName, "-p", "udp", "--sport", "67", "--dport", "68", "-j", "ACCEPT"}

	if err := runCmd("iptables", forwardIn...); err != nil {
		_ = tap.Close()
		return nil, Config{}, fmt.Errorf("nat add forward-in rule: %w", err)
	}
	if err := runCmd("iptables", forwardOut...); err != nil {
		_ = runCmd("iptables", swapAppendDelete(forwardIn)...)
		_ = tap.Close()
		return nil, Config{}, fmt.Errorf("nat add forward-out rule: %w", err)
	}
	if err := runCmd("iptables", masq...); err != nil {
		_ = runCmd("iptables", swapAppendDelete(forwardOut)...)
		_ = runCmd("iptables", swapAppendDelete(forwardIn)...)
		_ = tap.Close()
		return nil, Config{}, fmt.Errorf("nat add masquerade rule: %w", err)
	}
	if err := runCmd("iptables", dhcpIn...); err != nil {
		_ = runCmd("iptables", swapAppendDelete(masq)...)
		_ = runCmd("iptables", swapAppendDelete(forwardOut)...)
		_ = runCmd("iptables", swapAppendDelete(forwardIn)...)
		_ = tap.Close()
		return nil, Config{}, fmt.Errorf("nat add dhcp input rule: %w", err)
	}
	if err := runCmd("iptables", dhcpOut...); err != nil {
		_ = runCmd("iptables", swapAppendDelete(dhcpIn)...)
		_ = runCmd("iptables", swapAppendDelete(masq)...)
		_ = runCmd("iptables", swapAppendDelete(forwardOut)...)
		_ = runCmd("iptables", swapAppendDelete(forwardIn)...)
		_ = tap.Close()
		return nil, Config{}, fmt.Errorf("nat add dhcp output rule: %w", err)
	}

	dhcpCleanup, err := startDHCPServer(uid, tapName, cfg)
	if err != nil {
		_ = runCmd("iptables", swapAppendDelete(dhcpOut)...)
		_ = runCmd("iptables", swapAppendDelete(dhcpIn)...)
		_ = runCmd("iptables", swapAppendDelete(masq)...)
		_ = runCmd("iptables", swapAppendDelete(forwardOut)...)
		_ = runCmd("iptables", swapAppendDelete(forwardIn)...)
		_ = tap.Close()
		return nil, Config{}, err
	}

	n := &backend{ReadWriteCloser: tap}
	// Cleanups run in reverse order, so the release log is emitted last.
	n.cleanup = append(n.cleanup,
		func() { log.Info("NAT backend released") },
		dhcpCleanup,
		func() { cleanupCmd(log, "iptables", swapAppendDelete(dhcpOut)...) },
		func() { cleanupCmd(log, "iptables", swapAppendDelete(dhcpIn)...) },
		func() { cleanupCmd(log, "iptables", swapAppendDelete(masq)...) },
		func() { cleanupCmd(log, "iptables", swapAppendDelete(forwardOut)...) },
		func() { cleanupCmd(log, "iptables", swapAppendDelete(forwardIn)...) },
		func() { cleanupCmd(log, "ip", "addr", "del", cfg.GatewayIP+"/30", "dev", tapName) },
		func() { cleanupCmd(log, "ip", "link", "set", "dev", tapName, "down") },
	)
	log.Info("NAT backend ready", "subnet", cfg.SubnetCIDR, "gateway", cfg.GatewayIP, "guest_ip", cfg.GuestIP)

	return n, cfg, nil
}

// assignSubnet brings the TAP up and assigns it a gateway address from a /30
// that no other host interface is using. The host-wide lock is held until the
// address is assigned so concurrent VMs observe each other's allocations.
func assignSubnet(uid, tapName string) (Config, error) {
	unlock, err := lockNATAllocation()
	if err != nil {
		return Config{}, err
	}
	defer unlock()

	inUse, err := hostIPv4Networks()
	if err != nil {
		return Config{}, fmt.Errorf("nat list host addresses: %w", err)
	}
	cfg, err := allocateSubnet(uid, inUse)
	if err != nil {
		return Config{}, err
	}
	if err := runCmd("ip", "link", "set", "dev", tapName, "up"); err != nil {
		return Config{}, fmt.Errorf("nat link up %s: %w", tapName, err)
	}
	if err := runCmd("ip", "addr", "add", cfg.GatewayIP+"/30", "dev", tapName); err != nil {
		return Config{}, fmt.Errorf("nat address assign %s: %w", tapName, err)
	}
	return cfg, nil
}

func lockNATAllocation() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(natLockPath), 0o755); err != nil {
		return nil, fmt.Errorf("nat allocation lock dir: %w", err)
	}
	f, err := os.OpenFile(natLockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("nat allocation lock: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("nat allocation lock: %w", err)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}

func hostIPv4Networks() ([]*net.IPNet, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []*net.IPNet
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.To4() == nil {
			continue
		}
		out = append(out, ipn)
	}
	return out, nil
}

// allocateSubnet picks the /30 derived from uid, or the next free slot when
// that subnet overlaps an address already present on the host (for example
// another VM with the same or a colliding network identity).
func allocateSubnet(uid string, inUse []*net.IPNet) (Config, error) {
	h := sha1.Sum([]byte(uid))
	start := (int(h[0])<<8 | int(h[1])) % natSubnetSlots
	for i := 0; i < natSubnetSlots; i++ {
		cfg, subnet := subnetSlot((start + i) % natSubnetSlots)
		if !overlapsAny(subnet, inUse) {
			return cfg, nil
		}
	}
	return Config{}, fmt.Errorf("nat: no free subnet in 10.249.0.0/16")
}

func subnetSlot(idx int) (Config, *net.IPNet) {
	third := idx / 64
	fourth := (idx % 64) * 4
	cfg := Config{
		SubnetCIDR: fmt.Sprintf("10.249.%d.%d/30", third, fourth),
		GatewayIP:  fmt.Sprintf("10.249.%d.%d", third, fourth+1),
		GuestIP:    fmt.Sprintf("10.249.%d.%d", third, fourth+2),
	}
	return cfg, &net.IPNet{IP: net.IPv4(10, 249, byte(third), byte(fourth)).To4(), Mask: net.CIDRMask(30, 32)}
}

func overlapsAny(subnet *net.IPNet, nets []*net.IPNet) bool {
	for _, n := range nets {
		base := &net.IPNet{IP: n.IP.Mask(n.Mask), Mask: n.Mask}
		if base.Contains(subnet.IP) || subnet.Contains(base.IP) {
			return true
		}
	}
	return false
}

func swapAppendDelete(rule []string) []string {
	if len(rule) == 0 {
		return nil
	}
	out := make([]string, len(rule))
	copy(out, rule)
	for i := 0; i < len(out)-1; i++ {
		if out[i] == "-A" {
			out[i] = "-D"
			return out
		}
	}
	return out
}

func cleanupCmd(log *slog.Logger, name string, args ...string) {
	if err := runCmd(name, args...); err != nil {
		log.Warn("NAT cleanup command failed", "command", name+" "+strings.Join(args, " "), "error", err)
	}
}

func runCmd(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return err
		}
		return fmt.Errorf("%w: %s", err, msg)
	}
	return nil
}

func startDHCPServer(uid, tapName string, cfg Config) (func(), error) {
	log := slog.With("component", "dhcp", "vm", uid, "tap", tapName)
	serverIP := net.ParseIP(cfg.GatewayIP).To4()
	guestIP := net.ParseIP(cfg.GuestIP).To4()
	if serverIP == nil || guestIP == nil {
		return nil, fmt.Errorf("nat dhcp server invalid ip config gateway=%q guest=%q", cfg.GatewayIP, cfg.GuestIP)
	}
	_, subnet, err := net.ParseCIDR(cfg.SubnetCIDR)
	if err != nil {
		return nil, fmt.Errorf("nat dhcp server invalid subnet %q: %w", cfg.SubnetCIDR, err)
	}
	bcast := subnetBroadcastIPv4(subnet)
	if bcast == nil {
		return nil, fmt.Errorf("nat dhcp server could not derive broadcast for %q", cfg.SubnetCIDR)
	}

	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var controlErr error
			err := c.Control(func(fd uintptr) {
				_ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1)
				_ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
				if err := unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, tapName); err != nil {
					controlErr = fmt.Errorf("bind dhcp socket to %s: %w", tapName, err)
					return
				}
				if err := unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_BROADCAST, 1); err != nil {
					controlErr = fmt.Errorf("enable dhcp broadcast on %s: %w", tapName, err)
					return
				}
			})
			if err != nil {
				return err
			}
			return controlErr
		},
	}

	pc, err := lc.ListenPacket(context.Background(), "udp4", ":67")
	if err != nil {
		return nil, fmt.Errorf("nat dhcp server listen on %s: %w", tapName, err)
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, fmt.Errorf("nat dhcp server internal: unexpected packet conn type %T", pc)
	}
	log.Debug("DHCP server listening", "addr", "udp/67", "broadcast", bcast.String(), "guest_ip", guestIP.String())

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 1500)
		for {
			n, src, err := conn.ReadFromUDP(buf)
			if err != nil {
				select {
				case <-stop:
					return
				default:
					log.Error("DHCP server read failed; server stopped", "error", err)
					return
				}
			}
			if n < 240 {
				log.Debug("DHCP packet dropped: too short", "bytes", n, "src", src.String())
				continue
			}
			req := append([]byte(nil), buf[:n]...)
			if req[0] != 1 {
				log.Debug("DHCP packet dropped: not a BOOTREQUEST", "op", req[0])
				continue
			}
			msgType, ok := dhcpOptionByte(buf[:n], 53)
			if !ok {
				log.Debug("DHCP packet dropped: missing message type", "xid", fmt.Sprintf("%08x", dhcpXID(req)))
				continue
			}
			mac := dhcpCHAddr(req)
			xid := fmt.Sprintf("%08x", dhcpXID(req))
			log.Debug("DHCP request received", "type", dhcpTypeName(msgType), "mac", mac, "xid", xid)

			var replyType byte
			switch msgType {
			case 1:
				replyType = 2
			case 3:
				replyType = 5
			default:
				log.Debug("DHCP message ignored", "type", dhcpTypeName(msgType), "code", msgType, "mac", mac, "xid", xid)
				continue
			}

			yiaddr := guestIP
			if reqIP, ok := dhcpOptionIPv4(req, 50); ok {
				if reqIP.Equal(guestIP) {
					yiaddr = reqIP
				}
			}

			resp, err := buildDHCPReply(req, replyType, serverIP, yiaddr)
			if err != nil {
				log.Warn("DHCP reply build failed", "mac", mac, "xid", xid, "error", err)
				continue
			}

			dst := &net.UDPAddr{IP: net.IPv4bcast, Port: 68}
			if req[10]&0x80 == 0 {
				if ci := net.IP(req[12:16]).To4(); ci != nil && !ci.Equal(net.IPv4zero) {
					dst = &net.UDPAddr{IP: ci, Port: 68}
				}
			}
			sent := 0
			var sendErr error
			for _, target := range dhcpReplyTargets(dst, bcast) {
				if _, err := conn.WriteToUDP(resp, target); err != nil {
					sendErr = err
					log.Debug("DHCP reply send failed", "dst", target.String(), "xid", xid, "error", err)
					continue
				}
				sent++
			}
			if sent == 0 {
				log.Warn("DHCP reply could not be delivered", "type", dhcpTypeName(replyType), "mac", mac, "xid", xid, "error", sendErr)
				continue
			}
			if replyType == 5 {
				log.Info("DHCP lease granted", "mac", mac, "ip", yiaddr.String(), "gateway", serverIP.String(), "lease_seconds", dhcpLeaseSeconds)
			} else {
				log.Debug("DHCP offer sent", "mac", mac, "ip", yiaddr.String(), "xid", xid)
			}
		}
	}()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			close(stop)
			_ = conn.Close()
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
				log.Debug("DHCP server stopped")
			case <-time.After(2 * time.Second):
				log.Warn("DHCP server shutdown timed out waiting for reader")
			}
		})
	}

	return cleanup, nil
}

// dhcpReplyTargets returns the primary reply destination followed by the
// subnet and global broadcast addresses, skipping duplicates.
func dhcpReplyTargets(primary *net.UDPAddr, subnetBcast net.IP) []*net.UDPAddr {
	targets := []*net.UDPAddr{primary}
	if !primary.IP.Equal(subnetBcast) {
		targets = append(targets, &net.UDPAddr{IP: subnetBcast, Port: 68})
	}
	if !primary.IP.Equal(net.IPv4bcast) {
		targets = append(targets, &net.UDPAddr{IP: net.IPv4bcast, Port: 68})
	}
	return targets
}

func dhcpOptionByte(pkt []byte, key byte) (byte, bool) {
	if len(pkt) < 240 {
		return 0, false
	}
	if pkt[236] != 99 || pkt[237] != 130 || pkt[238] != 83 || pkt[239] != 99 {
		return 0, false
	}
	i := 240
	for i < len(pkt) {
		code := pkt[i]
		i++
		if code == 0 {
			continue
		}
		if code == 255 {
			break
		}
		if i >= len(pkt) {
			break
		}
		l := int(pkt[i])
		i++
		if i+l > len(pkt) {
			break
		}
		if code == key && l >= 1 {
			return pkt[i], true
		}
		i += l
	}
	return 0, false
}

func dhcpOptionIPv4(pkt []byte, key byte) (net.IP, bool) {
	if len(pkt) < 240 {
		return nil, false
	}
	if pkt[236] != 99 || pkt[237] != 130 || pkt[238] != 83 || pkt[239] != 99 {
		return nil, false
	}
	i := 240
	for i < len(pkt) {
		code := pkt[i]
		i++
		if code == 0 {
			continue
		}
		if code == 255 {
			break
		}
		if i >= len(pkt) {
			break
		}
		l := int(pkt[i])
		i++
		if i+l > len(pkt) {
			break
		}
		if code == key && l == 4 {
			return net.IPv4(pkt[i], pkt[i+1], pkt[i+2], pkt[i+3]).To4(), true
		}
		i += l
	}
	return nil, false
}

func subnetBroadcastIPv4(n *net.IPNet) net.IP {
	if n == nil {
		return nil
	}
	ip := n.IP.To4()
	if ip == nil {
		return nil
	}
	mask := net.IP(n.Mask).To4()
	if mask == nil {
		return nil
	}
	out := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		out[i] = ip[i] | ^mask[i]
	}
	return out
}

func buildDHCPReply(req []byte, msgType byte, serverIP, guestIP net.IP) ([]byte, error) {
	if len(req) < 240 {
		return nil, fmt.Errorf("dhcp request too short")
	}
	if len(serverIP) != 4 || len(guestIP) != 4 {
		return nil, fmt.Errorf("invalid dhcp ipv4 configuration")
	}

	reply := make([]byte, 240, 320)
	reply[0] = 2
	reply[1] = req[1]
	reply[2] = req[2]
	reply[3] = req[3]
	copy(reply[4:8], req[4:8])
	copy(reply[10:12], req[10:12])
	copy(reply[28:44], req[28:44])
	copy(reply[16:20], guestIP)
	copy(reply[20:24], serverIP)
	reply[236] = 99
	reply[237] = 130
	reply[238] = 83
	reply[239] = 99

	appendOption := func(code byte, value []byte) {
		reply = append(reply, code, byte(len(value)))
		reply = append(reply, value...)
	}

	appendOption(53, []byte{msgType})
	appendOption(54, []byte(serverIP.To4()))
	appendOption(1, []byte{255, 255, 255, 252})
	appendOption(3, []byte(serverIP.To4()))
	appendOption(6, []byte{1, 1, 1, 1, 8, 8, 8, 8})
	lease := make([]byte, 4)
	binary.BigEndian.PutUint32(lease, dhcpLeaseSeconds)
	appendOption(51, lease)
	appendOption(58, []byte{0x00, 0x00, 0x07, 0x08})
	appendOption(59, []byte{0x00, 0x00, 0x0c, 0xa8})
	reply = append(reply, 255)

	return reply, nil
}

func dhcpXID(pkt []byte) uint32 {
	if len(pkt) < 8 {
		return 0
	}
	return binary.BigEndian.Uint32(pkt[4:8])
}

func dhcpCHAddr(pkt []byte) string {
	if len(pkt) < 44 {
		return ""
	}
	hlen := int(pkt[2])
	if hlen <= 0 {
		hlen = 6
	}
	if hlen > 16 {
		hlen = 16
	}
	end := 28 + hlen
	if end > len(pkt) {
		end = len(pkt)
	}
	if end <= 28 {
		return ""
	}
	parts := make([]string, 0, end-28)
	for _, b := range pkt[28:end] {
		parts = append(parts, fmt.Sprintf("%02x", b))
	}
	return strings.Join(parts, ":")
}

func dhcpTypeName(t byte) string {
	switch t {
	case 1:
		return "discover"
	case 2:
		return "offer"
	case 3:
		return "request"
	case 5:
		return "ack"
	default:
		return "unknown"
	}
}
