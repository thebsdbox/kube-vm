package kubevm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"kube-vm/pkg/agentic"
	"kube-vm/pkg/agentic/egress"
	"kube-vm/vmconfig"
)

// parseEgressPolicy reads the optional "egress" start option. A policy
// attaches the layer-7 egress filter to the VM's single NAT interface.
func parseEgressPolicy(payload map[string]any) (*egress.Policy, error) {
	raw, ok := payload["egress"]
	if !ok {
		return nil, nil
	}
	if _, isObject := raw.(map[string]any); !isObject {
		return nil, errors.New("vm: egress must be an object")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, errors.New("vm: invalid egress policy")
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var policy egress.Policy
	if err := decoder.Decode(&policy); err != nil {
		return nil, fmt.Errorf("vm: invalid egress policy: %w", err)
	}
	policy, err = egress.NormalizePolicy(policy)
	if err != nil {
		return nil, fmt.Errorf("vm: %w", err)
	}
	return &policy, nil
}

// startEgress attaches the filter before the guest runs, so the guest never
// has unfiltered network access.
func (c *vmController) startEgress(policy egress.Policy, onDecision func(uid string, d egress.Decision)) error {
	if len(c.networkInterfaces) != 1 || !c.networkInterfaces[0].NAT {
		return errors.New("an egress policy requires exactly one NAT network interface")
	}
	nic := c.networkInterfaces[0]
	if nic.Tap == "" || nic.NATGateway == "" || nic.NATGuestIP == "" {
		return errors.New("the NAT interface has no host addressing")
	}
	uid := c.uid
	// The filter is closed explicitly after the VM stops; tying it to the VM
	// context would drop the rules while vCPUs may still be running.
	filter, err := egress.Start(context.Background(), egress.Config{
		Tap: nic.Tap, Gateway: nic.NATGateway, GuestIP: nic.NATGuestIP, Policy: policy,
		OnDecision: func(d egress.Decision) {
			if !d.Allowed {
				c.logger().Info("Egress denied", "kind", d.Kind, "host", d.Host, "reason", d.Reason)
			}
			if onDecision != nil {
				onDecision(uid, d)
			}
		},
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.egress = filter
	c.mu.Unlock()
	return nil
}

func (c *vmController) closeEgress() {
	c.mu.Lock()
	filter := c.egress
	c.egress = nil
	c.mu.Unlock()
	if filter != nil {
		if err := filter.Close(); err != nil {
			c.logger().Warn("Egress filter cleanup failed", "error", err)
		}
	}
}

func (s *vmServer) egressFilter(uid string) agentic.EgressController {
	s.mu.Lock()
	vmc := s.vms[uid]
	s.mu.Unlock()
	if vmc == nil {
		return nil
	}
	vmc.mu.Lock()
	defer vmc.mu.Unlock()
	if vmc.egress == nil {
		// Return an untyped nil so callers can compare against nil.
		return nil
	}
	return vmc.egress
}

func (s *vmServer) recordEgress(uid string, d egress.Decision) {
	if s.agentic != nil {
		s.agentic.RecordEgress(uid, d)
	}
}

// startAgentic opens the agentic session manager. A failure leaves the rest
// of the daemon usable; agent requests then report the cause.
func (s *vmServer) startAgentic() {
	manager, err := agentic.NewManager(agentic.Options{
		Dir: filepath.Join(filepath.Dir(s.configsPath), "agentic"),
		Backend: agentic.Backend{
			Start:         s.Start,
			Examine:       s.Examine,
			Shutdown:      s.Shutdown,
			Delete:        s.Delete,
			ProtectMemory: s.ProtectMemory,
			VSockSocket:   func(uid string) string { return vmconfig.VSockSocketPath(s.socketPath, uid) },
			Egress:        s.egressFilter,
		},
		Logger: slog.With("component", "agentic"),
	})
	if err != nil {
		slog.Error("Agentic sessions unavailable", "error", err)
		s.agenticErr = err
		return
	}
	s.agentic = manager
}

// Agent serves the "agent" control action.
func (s *vmServer) Agent(actor, op string, payload map[string]any) (any, error) {
	if s.agentic == nil {
		if s.agenticErr != nil {
			return nil, fmt.Errorf("agentic sessions are unavailable: %w", s.agenticErr)
		}
		return nil, errors.New("agentic sessions are unavailable")
	}
	return s.agentic.Dispatch(agentic.ControlActor(actor), op, payload)
}
