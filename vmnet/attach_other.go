//go:build !linux

package vmnet

import (
	"errors"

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
	if natMode {
		return Config{}, errors.New("nat networking is only supported on linux")
	}
	if vhostNet {
		return Config{}, errors.New("vhost-net is only supported on linux")
	}
	if tapName == "" {
		return Config{}, nil
	}
	tap, name, err := virtio.OpenTAP(tapName)
	if err != nil {
		return Config{}, err
	}
	countedBackend, nicStats := wrapCountingBackend(tap, name, "tap")
	cfg.Devices = append(cfg.Devices, &virtio.NetDevice{Backend: countedBackend, MAC: nic.MAC})
	return Config{TapName: name, NICs: []NICStatsSource{nicStats}}, nil
}
