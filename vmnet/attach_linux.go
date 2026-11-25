//go:build linux

package vmnet

import (
	"errors"
	"log/slog"

	"kube-vm/nat"
	"kube-vm/virtio"
	"kube-vm/vmm"
)

type Config struct {
	TapName    string
	NAT        bool
	VhostNet   bool
	NATSubnet  string
	NATGateway string
	NATGuestIP string
	NICs       []NICStatsSource
	Interfaces []InterfaceConfig
}

func AttachDevice(cfg *vmm.Config, uid string, nic virtio.NetworkConfig) (Config, error) {
	tapName, natMode, vhostNet := nic.Tap, nic.NAT, nic.Vhost
	if natMode && tapName != "" {
		return Config{}, errors.New("network: -nat and -tap are mutually exclusive")
	}
	if vhostNet && natMode {
		return Config{}, errors.New("network: -vhost-net cannot be used with -nat")
	}
	if natMode {
		backend, natCfg, err := nat.OpenBackend(uid)
		if err != nil {
			return Config{}, err
		}
		countedBackend, nicStats := wrapCountingBackend(backend, natCfg.TapName, "nat")
		cfg.Devices = append(cfg.Devices, &virtio.NetDevice{Backend: countedBackend, MAC: nic.MAC})
		return Config{
			TapName:    natCfg.TapName,
			NAT:        true,
			NATSubnet:  natCfg.SubnetCIDR,
			NATGateway: natCfg.GatewayIP,
			NATGuestIP: natCfg.GuestIP,
			NICs:       []NICStatsSource{nicStats},
		}, nil
	}
	if tapName == "" {
		if vhostNet {
			return Config{}, errors.New("network: -vhost-net requires -tap")
		}
		return Config{}, nil
	}
	if vhostNet {
		return Config{}, errors.New("network: vhost-net is not implemented")
	}

	tap, name, err := virtio.OpenTAP(tapName)
	if err != nil {
		return Config{}, err
	}
	countedBackend, nicStats := wrapCountingBackend(tap, name, "tap")
	cfg.Devices = append(cfg.Devices, &virtio.NetDevice{Backend: countedBackend, MAC: nic.MAC})
	slog.Info("TAP network interface attached", "vm", uid, "tap", name, "mac", nic.MAC, "switch", nic.Switch)
	return Config{TapName: name, NICs: []NICStatsSource{nicStats}}, nil
}
