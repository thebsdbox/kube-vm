package automation

import (
	"fmt"
	"strconv"
	"strings"

	"kube-vm/pkg/guestconfig"
)

// prepareGuestConfig adapts a template's guest_config for one automation
// node. Unless the step overrides guest_config (typically with {{vm.*}}
// variables), MACs follow the per-node NIC MACs and multi-VM steps get a
// unique hostname. Static addressing on the NAT interface needs an explicit
// step host because SSH otherwise targets the NAT lease address.
func prepareGuestConfig(payload map[string]any, s Step, index int, templateMACs []string) error {
	raw, exists := payload["guest_config"]
	if !exists || raw == nil {
		return nil
	}
	cfg, err := guestconfig.FromPayload(raw)
	if err != nil || cfg == nil {
		return err
	}
	_, overridden := s.Overrides["guest_config"]
	if !overridden {
		remapGuestMACs(cfg, templateMACs, payloadMACs(payload))
		if s.Count > 1 {
			if cfg, err = cfg.ForInstance(strconv.Itoa(index)); err != nil {
				return fmt.Errorf("step %q: %w (override guest_config with {{vm.index}} addresses)", s.Name, err)
			}
		}
	}
	if strings.TrimSpace(s.Host) == "" && natInterfaceManaged(cfg, payload) {
		return fmt.Errorf("step %q: guest_config disables DHCP on the NAT interface; set the step host (Guest IP override) so SSH does not rely on the NAT lease", s.Name)
	}
	payload["guest_config"] = cfg
	return nil
}

// payloadMACs lists configured MACs in guest device order.
func payloadMACs(payload map[string]any) []string {
	if rows, ok := payload["nics"].([]any); ok {
		macs := make([]string, len(rows))
		for i, row := range rows {
			if nic, ok := row.(map[string]any); ok {
				mac, _ := nic["mac"].(string)
				macs[i] = strings.ToLower(strings.TrimSpace(mac))
			}
		}
		return macs
	}
	mac, _ := payload["mac"].(string)
	return []string{strings.ToLower(strings.TrimSpace(mac))}
}

func remapGuestMACs(cfg *guestconfig.Config, before, after []string) {
	if cfg.Network == nil {
		return
	}
	moved := map[string]string{}
	for i, old := range before {
		if i < len(after) && old != "" && after[i] != "" && old != after[i] {
			moved[old] = after[i]
		}
	}
	for i, iface := range cfg.Network.Interfaces {
		if mac, ok := moved[iface.MAC]; ok {
			cfg.Network.Interfaces[i].MAC = mac
		}
	}
}

// natInterfaceManaged reports whether guest_config moves the NAT interface
// off DHCP.
func natInterfaceManaged(cfg *guestconfig.Config, payload map[string]any) bool {
	if cfg.Network == nil {
		return false
	}
	natIndex, natMAC := -1, ""
	if rows, ok := payload["nics"].([]any); ok {
		for i, row := range rows {
			nic, _ := row.(map[string]any)
			if nat, _ := nic["nat"].(bool); nat {
				natIndex = i
				mac, _ := nic["mac"].(string)
				natMAC = strings.ToLower(strings.TrimSpace(mac))
				break
			}
		}
	} else if nat, _ := payload["nat"].(bool); nat {
		natIndex = 0
		mac, _ := payload["mac"].(string)
		natMAC = strings.ToLower(strings.TrimSpace(mac))
	}
	if natIndex < 0 {
		return false
	}
	name := "eth" + strconv.Itoa(natIndex)
	for _, iface := range cfg.Network.Interfaces {
		if iface.Mode == guestconfig.ModeDHCP {
			continue
		}
		if iface.MAC != "" && natMAC != "" {
			if iface.MAC == natMAC {
				return true
			}
			continue
		}
		if iface.Name == name {
			return true
		}
	}
	return false
}
