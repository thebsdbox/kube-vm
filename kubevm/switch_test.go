package kubevm

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"kube-vm/control"
	"kube-vm/virtio"
	"kube-vm/vmm"
)

func TestRegisterSwitchPortsBeforeRunAndRemoveOnShutdown(t *testing.T) {
	var mu sync.Mutex
	var registered, removed, prepared []string
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			var port struct {
				ID, Interface, MAC string
			}
			if err := json.NewDecoder(r.Body).Decode(&port); err != nil {
				t.Error(err)
			}
			if port.MAC == "" || port.Interface == "" {
				t.Errorf("missing port identity: %+v", port)
			}
			registered = append(registered, port.ID)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": port.ID, "interface": port.Interface, "mac": port.MAC, "ifindex": 2,
			})
		case http.MethodDelete:
			removed = append(removed, strings.TrimPrefix(r.URL.Path, "/v1/ports/"))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected switch method %s", r.Method)
		}
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	c := &vmController{
		uid: "guest", ctx: context.Background(), switchSocket: socket,
		networkInterfaces: []control.VMNetworkInterface{
			{NetworkConfig: virtio.NetworkConfig{Tap: "nat-tap", NAT: true}},
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap1", MAC: "02:00:00:00:00:01", Switch: true}},
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap2", MAC: "02:00:00:00:00:02", Switch: true}},
		},
	}
	if err := c.registerSwitchPorts(func(name string) error {
		prepared = append(prepared, name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if !reflect.DeepEqual(registered, []string{"guest.eth1", "guest.eth2"}) ||
		!reflect.DeepEqual(prepared, []string{"tap1", "tap2"}) {
		t.Errorf("registered=%v prepared=%v", registered, prepared)
	}
	mu.Unlock()
	if err := c.shutdown(func(_ *vmm.VM) error { return nil }); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(removed, registered) || len(c.switchPorts) != 0 {
		t.Fatalf("registered=%v removed=%v pending=%v", registered, removed, c.switchPorts)
	}
}

func TestSwitchRemovalFailureCanBeRetried(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	fail := true
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"cleanup pending"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	c := &vmController{uid: "guest", switchSocket: socket, switchPorts: []string{"guest.eth0"}}
	if err := c.shutdown(func(*vmm.VM) error { return nil }); err == nil || !strings.Contains(err.Error(), "cleanup pending") {
		t.Fatalf("failed removal: %v", err)
	}
	if len(c.switchPorts) != 1 || c.stoppedAt.IsZero() == false {
		t.Fatalf("lost pending registration: %+v", c.switchPorts)
	}
	fail = false
	if err := c.shutdown(func(*vmm.VM) error { return nil }); err != nil || len(c.switchPorts) != 0 {
		t.Fatalf("retry removal: %v pending=%v", err, c.switchPorts)
	}
}

func TestRegisterSwitchPortsWithoutSocketFailsBeforePreparingTAP(t *testing.T) {
	c := &vmController{uid: "guest", networkInterfaces: []control.VMNetworkInterface{
		{NetworkConfig: virtio.NetworkConfig{Tap: "tap0", MAC: "02:00:00:00:00:01", Switch: true}},
	}}
	err := c.registerSwitchPorts(func(string) error {
		t.Fatal("prepared TAP without a switch socket")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("missing socket: %v", err)
	}
}

func TestRegisterSwitchPortsFailurePreservesEarlierPortsForRollback(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var removed bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			removed = true
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var port struct{ ID string }
		_ = json.NewDecoder(r.Body).Decode(&port)
		if port.ID == "guest.eth1" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"conflict"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": port.ID, "interface": "tap0", "mac": "02:00:00:00:00:01", "ifindex": 2,
		})
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	c := &vmController{uid: "guest", ctx: context.Background(), switchSocket: socket,
		networkInterfaces: []control.VMNetworkInterface{
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap0", MAC: "02:00:00:00:00:01", Switch: true}},
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap1", MAC: "02:00:00:00:00:02", Switch: true}},
		},
	}
	if err := c.registerSwitchPorts(func(string) error { return nil }); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("second registration: %v", err)
	}
	if !reflect.DeepEqual(c.switchPorts, []string{"guest.eth0"}) {
		t.Fatalf("rollback list: %v", c.switchPorts)
	}
	if err := c.shutdown(func(_ *vmm.VM) error { return errors.New("unexpected close") }); err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Fatal("earlier registration was not rolled back")
	}
}
