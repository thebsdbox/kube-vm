package vmnet

import (
	"errors"
	"fmt"
	"io"
	"sync/atomic"

	"kube-vm/virtio"
	"kube-vm/vmm"
)

type InterfaceConfig struct {
	TapName    string
	NAT        bool
	VhostNet   bool
	NATSubnet  string
	NATGateway string
	NATGuestIP string
}

// AttachDevices installs network interfaces in guest device order.
func AttachDevices(cfg *vmm.Config, uid string, interfaces []virtio.NetworkConfig) (Config, error) {
	return attachDevices(cfg, uid, interfaces, AttachDevice)
}

func attachDevices(cfg *vmm.Config, uid string, interfaces []virtio.NetworkConfig, attach func(*vmm.Config, string, virtio.NetworkConfig) (Config, error)) (Config, error) {
	var result Config
	interfaces = append([]virtio.NetworkConfig(nil), interfaces...)
	seenTAPs := make(map[string]bool)
	seenMACs := make(map[string]bool)
	for i, nic := range interfaces {
		if nic.Switch && (nic.Tap == "" || nic.NAT || nic.MAC == "") {
			return Config{}, fmt.Errorf("network interface %d: switch requires TAP and guest MAC, without NAT", i+1)
		}
		if nic.NAT && nic.Tap != "" {
			return Config{}, fmt.Errorf("network interface %d: NAT and TAP are mutually exclusive", i+1)
		}
		if nic.Vhost && nic.Tap == "" {
			return Config{}, fmt.Errorf("network interface %d: vhost-net requires TAP", i+1)
		}
		if nic.Tap != "" && seenTAPs[nic.Tap] {
			return Config{}, fmt.Errorf("network interface %d: duplicate TAP %q", i+1, nic.Tap)
		}
		mac, err := virtio.ParseMAC(nic.MAC)
		if err != nil {
			return Config{}, fmt.Errorf("network interface %d: %w", i+1, err)
		}
		if mac != nil {
			if nic.Tap == "" && !nic.NAT {
				return Config{}, fmt.Errorf("network interface %d: MAC requires NAT or TAP", i+1)
			}
			if seenMACs[mac.String()] {
				return Config{}, fmt.Errorf("network interface %d: duplicate MAC %s", i+1, mac)
			}
			seenMACs[mac.String()] = true
			interfaces[i].MAC = mac.String()
		}
		seenTAPs[nic.Tap] = true
	}
	for i, nic := range interfaces {
		if !nic.NAT && nic.Tap == "" {
			continue
		}
		networkUID := uid
		if nic.NAT && i > 0 {
			networkUID = fmt.Sprintf("%s-nic-%d", uid, i)
		}
		one, err := attach(cfg, networkUID, nic)
		if err != nil {
			return Config{}, fmt.Errorf("network interface %d: %w", i+1, err)
		}
		if len(one.NICs) != 1 {
			return Config{}, errors.New("network: backend did not provide one interface")
		}
		result.Interfaces = append(result.Interfaces, InterfaceConfig{
			TapName: one.TapName, NAT: one.NAT, VhostNet: one.VhostNet,
			NATSubnet: one.NATSubnet, NATGateway: one.NATGateway, NATGuestIP: one.NATGuestIP,
		})
		result.NICs = append(result.NICs, one.NICs...)
		if one.NAT && result.NATGuestIP == "" {
			result.NATSubnet, result.NATGateway, result.NATGuestIP = one.NATSubnet, one.NATGateway, one.NATGuestIP
		}
		if len(result.Interfaces) == 1 {
			result.TapName, result.NAT, result.VhostNet = one.TapName, one.NAT, one.VhostNet
		}
	}
	return result, nil
}

// NICStats describes host-side packet counters for a VM network interface.
type NICStats struct {
	Name      string `json:"name"`
	Mode      string `json:"mode"`
	RXPackets uint64 `json:"rx_packets"`
	RXBytes   uint64 `json:"rx_bytes"`
	TXPackets uint64 `json:"tx_packets"`
	TXBytes   uint64 `json:"tx_bytes"`
}

// NICStatsSource produces point-in-time NIC counter snapshots.
type NICStatsSource interface {
	Snapshot() NICStats
}

type countingBackend struct {
	io.ReadWriteCloser
	name      string
	mode      string
	rxPackets atomic.Uint64
	rxBytes   atomic.Uint64
	txPackets atomic.Uint64
	txBytes   atomic.Uint64
}

func wrapCountingBackend(backend io.ReadWriteCloser, name, mode string) (io.ReadWriteCloser, NICStatsSource) {
	cb := &countingBackend{ReadWriteCloser: backend, name: name, mode: mode}
	return cb, cb
}

func (b *countingBackend) Read(p []byte) (int, error) {
	n, err := b.ReadWriteCloser.Read(p)
	if n > 0 {
		b.rxPackets.Add(1)
		b.rxBytes.Add(uint64(n))
	}
	return n, err
}

func (b *countingBackend) Write(p []byte) (int, error) {
	n, err := b.ReadWriteCloser.Write(p)
	if n > 0 {
		b.txPackets.Add(1)
		b.txBytes.Add(uint64(n))
	}
	return n, err
}

func (b *countingBackend) Snapshot() NICStats {
	return NICStats{
		Name:      b.name,
		Mode:      b.mode,
		RXPackets: b.rxPackets.Load(),
		RXBytes:   b.rxBytes.Load(),
		TXPackets: b.txPackets.Load(),
		TXBytes:   b.txBytes.Load(),
	}
}
