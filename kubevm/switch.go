package kubevm

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"kube-vm/switchclient"
	"kube-vm/virtio"
)

func (s *vmServer) setSwitchPort(ctx context.Context, uid string, nicIndex int, connected bool, guestMAC string) error {
	s.mu.Lock()
	vm := s.vms[uid]
	s.mu.Unlock()
	if vm == nil {
		return errors.New("vm: instance not found")
	}
	return vm.setSwitchPort(ctx, nicIndex, connected, guestMAC, func(name string) error {
		return exec.CommandContext(ctx, "ip", "link", "set", "dev", name, "up").Run()
	})
}

func (c *vmController) setSwitchPort(ctx context.Context, nicIndex int, connected bool, guestMAC string, prepareTAP func(string) error) error {
	// Serialize socket operations with shutdown so a late registration cannot
	// outlive its VM or lose its cleanup record.
	c.switchMu.Lock()
	defer c.switchMu.Unlock()
	c.mu.Lock()
	if c.shuttingDown || (connected && (!c.stoppedAt.IsZero() || c.vm == nil)) {
		c.mu.Unlock()
		return errors.New("vm: instance is not running")
	}
	if nicIndex < 0 || nicIndex >= len(c.networkInterfaces) {
		c.mu.Unlock()
		return errors.New("vm: network interface not found")
	}
	nic := c.networkInterfaces[nicIndex]
	c.mu.Unlock()
	if nic.Tap == "" || nic.NAT {
		return errors.New("vm: switch requires an existing TAP interface, not NAT")
	}
	mac := nic.MAC
	if connected {
		if guestMAC != "" {
			parsed, err := virtio.ParseMAC(guestMAC)
			if err != nil || parsed == nil {
				return errors.New("vm: enter the actual nonzero unicast guest MAC")
			}
			if mac != "" && !strings.EqualFold(mac, parsed.String()) {
				return errors.New("vm: guest MAC does not match the VM's configured MAC")
			}
			mac = parsed.String()
		}
		if mac == "" {
			return errors.New("vm: enter the actual guest MAC; the host TAP MAC must not be used")
		}
	}
	ports, err := switchclient.List(ctx, c.switchSocket)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("%s.eth%d", c.uid, nicIndex)
	found := false
	for _, port := range ports {
		if port.Interface == nic.Tap && (nic.MAC == "" || strings.EqualFold(port.MAC, nic.MAC)) {
			id = port.ID
			found = true
			break
		}
	}
	if !connected && !found {
		return errors.New("vm: TAP and guest MAC are not registered on the switch")
	}
	if connected {
		if err := prepareTAP(nic.Tap); err != nil {
			return fmt.Errorf("vm: bring switch TAP %s up: %w", nic.Tap, err)
		}
		registered, registerErr := switchclient.Register(ctx, c.switchSocket, switchclient.Port{ID: id, Interface: nic.Tap, MAC: mac})
		var reconcileErr error
		if registerErr != nil {
			// A failed/cancelled request can still leave a cleanup-pending port.
			reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			current, err := switchclient.List(reconcileCtx, c.switchSocket)
			reconcileErr = err
			for _, port := range current {
				if port.ID == id && port.Interface == nic.Tap && strings.EqualFold(port.MAC, mac) {
					registered = port
					break
				}
			}
		}
		if registered.ID != "" && !slices.Contains(c.switchPorts, registered.ID) {
			c.switchPorts = append(c.switchPorts, registered.ID)
		}
		if registerErr != nil {
			return errors.Join(registerErr, reconcileErr)
		}
		c.logger().Info("Switch port registered", "port", registered.ID, "tap", nic.Tap, "mac", mac)
	} else {
		if err := switchclient.Remove(ctx, c.switchSocket, id); err != nil {
			return err
		}
		c.switchPorts = slices.DeleteFunc(c.switchPorts, func(existing string) bool { return existing == id })
		c.logger().Info("Switch port removed", "port", id, "tap", nic.Tap)
	}
	c.mu.Lock()
	c.networkInterfaces[nicIndex].Switch = connected
	c.mu.Unlock()
	return nil
}
