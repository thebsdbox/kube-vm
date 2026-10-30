// Package switchclient registers VM TAP ports with kube-vm-switch over its Unix socket.
package switchclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"kube-vm/virtio"
)

const DefaultSocket = "/run/kube-vm-switch/control.sock"

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type Port struct {
	ID             string `json:"id"`
	Interface      string `json:"interface"`
	MAC            string `json:"mac"`
	IfIndex        int    `json:"ifindex,omitempty"`
	CleanupPending bool   `json:"cleanup_pending,omitempty"`
}

// List returns the switch's current registrations, including pending cleanup.
func List(ctx context.Context, socket string) ([]Port, error) {
	if socket == "" {
		return nil, errors.New("switch socket is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/v1/ports", nil)
	if err != nil {
		return nil, err
	}
	resp, err := newClient(socket).Do(req)
	if err != nil {
		return nil, fmt.Errorf("list switch ports: %w", err)
	}
	defer resp.Body.Close()
	const limit = 128 * 1024
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read switch ports: %w", err)
	}
	if len(data) > limit {
		return nil, errors.New("switch port list exceeds 128 KiB")
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &failure) != nil || failure.Error == "" {
			failure.Error = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("list switch ports: HTTP %d: %s", resp.StatusCode, failure.Error)
	}
	var ports []Port
	if err := json.Unmarshal(data, &ports); err != nil {
		return nil, fmt.Errorf("decode switch ports: %w", err)
	}
	if ports == nil {
		ports = []Port{}
	}
	return ports, nil
}

func Register(ctx context.Context, socket string, port Port) (Port, error) {
	if socket == "" {
		return Port{}, errors.New("switch socket is not configured")
	}
	if !validID.MatchString(port.ID) || port.Interface == "" || len(port.Interface) > 15 {
		return Port{}, errors.New("switch registration requires a valid VM NIC ID and TAP interface")
	}
	mac, err := virtio.ParseMAC(port.MAC)
	if err != nil || mac == nil {
		return Port{}, errors.New("switch registration requires a nonzero unicast Ethernet guest MAC")
	}
	port.MAC = mac.String()
	body, err := json.Marshal(port)
	if err != nil {
		return Port{}, fmt.Errorf("encode switch registration: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/v1/ports", bytes.NewReader(body))
	if err != nil {
		return Port{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := newClient(socket).Do(req)
	if err != nil {
		return Port{}, fmt.Errorf("switch registration: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return Port{}, fmt.Errorf("read switch response: %w", err)
	}
	if len(data) > 4096 {
		return Port{}, errors.New("switch response exceeds 4096 bytes")
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &failure) != nil || failure.Error == "" {
			failure.Error = http.StatusText(resp.StatusCode)
		}
		return Port{}, fmt.Errorf("switch registration: HTTP %d: %s", resp.StatusCode, failure.Error)
	}
	var registered Port
	if err := json.Unmarshal(data, &registered); err != nil {
		return Port{}, fmt.Errorf("decode switch response: %w", err)
	}
	if registered.CleanupPending {
		return Port{}, fmt.Errorf("switch port %s cleanup is pending; remove it before retrying", port.ID)
	}
	if registered.ID != port.ID || registered.Interface != port.Interface || registered.MAC != port.MAC || registered.IfIndex <= 0 {
		return Port{}, errors.New("switch returned an invalid port registration")
	}
	return registered, nil
}

func newClient(socket string) *http.Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Remove unregisters a port after its VM stops.
func Remove(ctx context.Context, socket, id string) error {
	if socket == "" || !validID.MatchString(id) {
		return errors.New("invalid switch socket or port ID")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://unix/v1/ports/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	resp, err := newClient(socket).Do(req)
	if err != nil {
		return fmt.Errorf("switch removal: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return fmt.Errorf("read switch response: %w", err)
	}
	if len(data) > 4096 {
		return errors.New("switch response exceeds 4096 bytes")
	}
	if resp.StatusCode != http.StatusNoContent {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &failure) != nil || failure.Error == "" {
			failure.Error = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("switch removal: HTTP %d: %s", resp.StatusCode, failure.Error)
	}
	if len(data) != 0 {
		return errors.New("unexpected body in switch removal response")
	}
	return nil
}
