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
	"sync/atomic"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/switchclient"
	"kube-vm/virtio"
	"kube-vm/vmm"
)

func TestManualSwitchConnections(t *testing.T) {
	c, fail, ports := manualSwitchFixture(t)
	ctx := context.Background()
	var prepared string
	prepare := func(name string) error { prepared = name; return nil }
	for _, index := range []int{-1, 0, 2, 3} {
		if err := c.setSwitchPort(ctx, index, true, "", prepare); err == nil {
			t.Errorf("ineligible NIC %d accepted", index)
		}
	}
	if prepared != "" {
		t.Fatal("ineligible NIC prepared")
	}
	for _, mac := range []string{"01:00:00:00:00:01", "00:00:00:00:00:00", "not-a-mac", "02:00:00:00:00:09"} {
		if err := c.setSwitchPort(ctx, 1, true, mac, prepare); err == nil {
			t.Errorf("invalid or conflicting guest MAC accepted: %s", mac)
		}
	}
	if err := c.setSwitchPort(ctx, 1, true, "", prepare); err != nil {
		t.Fatal(err)
	}
	if prepared != "tap1" || !reflect.DeepEqual(c.switchPorts, []string{"guest.eth1"}) || !c.networkInterfaces[1].Switch || ports() != 1 {
		t.Fatalf("manual registration not tracked: %+v", c.switchPorts)
	}
	if err := c.setSwitchPort(ctx, 1, true, "", prepare); err != nil || len(c.switchPorts) != 1 {
		t.Fatalf("duplicate registration: %v / %v", err, c.switchPorts)
	}
	fail.Store(true)
	if err := c.setSwitchPort(ctx, 1, false, "", prepare); err == nil || len(c.switchPorts) != 1 || !c.networkInterfaces[1].Switch {
		t.Fatal("failed removal lost cleanup state")
	}
	fail.Store(false)
	if err := c.setSwitchPort(ctx, 1, false, "", prepare); err != nil {
		t.Fatal(err)
	}
	if ports() != 0 || len(c.switchPorts) != 0 || c.networkInterfaces[1].Switch {
		t.Fatal("manual removal left registration state")
	}
	if err := c.setSwitchPort(ctx, 2, true, "02:00:00:00:00:AA", prepare); err != nil || ports() != 1 {
		t.Fatalf("guest-selected MAC registration: %v", err)
	}
	if c.networkInterfaces[2].MAC != "" {
		t.Fatal("registration must not change the guest's advertised MAC")
	}
	if err := c.setSwitchPort(ctx, 2, false, "", prepare); err != nil || ports() != 0 {
		t.Fatalf("guest-selected MAC removal: %v", err)
	}
	// Match a registration created outside this daemon, not just its default ID.
	_, err := switchclient.Register(ctx, c.switchSocket, switchclient.Port{ID: "external-port", Interface: "tap1", MAC: "02:00:00:00:00:01"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.setSwitchPort(ctx, 1, false, "", prepare); err != nil || ports() != 0 {
		t.Fatalf("external port removal: %v", err)
	}
	// A mismatched port with the canonical ID must never be removed.
	_, err = switchclient.Register(ctx, c.switchSocket, switchclient.Port{ID: "guest.eth1", Interface: "other-tap", MAC: "02:00:00:00:00:09"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.setSwitchPort(ctx, 1, false, "", prepare); err == nil || ports() != 1 {
		t.Fatal("removed unrelated port")
	}
	if err := switchclient.Remove(ctx, c.switchSocket, "guest.eth1"); err != nil {
		t.Fatal(err)
	}
	if err := c.setSwitchPort(ctx, 1, true, "", func(string) error { return errors.New("TAP down") }); err == nil || ports() != 0 {
		t.Fatal("TAP preparation failure ignored")
	}
	if err := c.setSwitchPort(ctx, 1, true, "", prepare); err != nil {
		t.Fatal(err)
	}
	if err := c.shutdown(func(*vmm.VM) error { return nil }); err != nil || ports() != 0 || len(c.switchPorts) != 0 {
		t.Fatalf("manual port not removed on shutdown: %v", err)
	}
	if err := c.setSwitchPort(ctx, 1, true, "", prepare); err == nil {
		t.Fatal("stopped VM connected")
	}
	s := &vmServer{vms: map[string]*vmController{}}
	if err := s.setSwitchPort(ctx, "missing", 0, true, ""); err == nil {
		t.Fatal("missing VM accepted")
	}
}

func TestManualSwitchRegistrationRacingShutdown(t *testing.T) {
	c, _, ports := manualSwitchFixture(t)
	preparing, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	addDone, stopDone := make(chan error, 1), make(chan error, 1)
	go func() {
		addDone <- c.setSwitchPort(context.Background(), 1, true, "", func(string) error {
			close(preparing)
			<-release
			return nil
		})
	}()
	select {
	case <-preparing:
	case <-time.After(5 * time.Second):
		t.Fatal("registration never reached TAP preparation")
	}
	go func() {
		stopDone <- c.shutdown(func(*vmm.VM) error { close(closed); return nil })
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("shutdown blocked before closing VM")
	}
	close(release)
	for _, done := range []chan error{addDone, stopDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("switch operation deadlocked")
		}
	}
	if ports() != 0 || len(c.switchPorts) != 0 {
		t.Fatal("late registration escaped VM shutdown")
	}
}

func TestManualSwitchFailedRegistrationRetainsCleanup(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var pending, removed atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			ports := []switchclient.Port{}
			if pending.Load() {
				ports = append(ports, switchclient.Port{ID: "guest.eth0", Interface: "tap0", MAC: "02:00:00:00:00:01", CleanupPending: true})
			}
			_ = json.NewEncoder(w).Encode(ports)
		case http.MethodPost:
			pending.Store(true)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"backend operation failed"}`))
		case http.MethodDelete:
			removed.Store(true)
			w.WriteHeader(http.StatusNoContent)
		}
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	c := &vmController{
		uid: "guest", switchSocket: socket, vm: &vmm.VM{},
		networkInterfaces: []control.VMNetworkInterface{
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap0", MAC: "02:00:00:00:00:01"}},
		},
	}
	if err := c.setSwitchPort(context.Background(), 0, true, "", func(string) error { return nil }); err == nil {
		t.Fatal("registration error hidden")
	}
	if !reflect.DeepEqual(c.switchPorts, []string{"guest.eth0"}) {
		t.Fatalf("pending cleanup not tracked: %v", c.switchPorts)
	}
	if err := c.shutdown(func(*vmm.VM) error { return nil }); err != nil || !removed.Load() {
		t.Fatalf("pending port escaped shutdown: %v", err)
	}
}

func manualSwitchFixture(t *testing.T) (*vmController, *atomic.Bool, func() int) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	fail := new(atomic.Bool)
	ports := map[string]switchclient.Port{}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail.Load() && r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"cleanup pending"}`))
			return
		}
		switch r.Method {
		case http.MethodGet:
			items := []switchclient.Port{}
			for _, port := range ports {
				items = append(items, port)
			}
			_ = json.NewEncoder(w).Encode(items)
		case http.MethodPost:
			var port switchclient.Port
			if err := json.NewDecoder(r.Body).Decode(&port); err != nil {
				t.Error(err)
			}
			port.IfIndex = 42
			ports[port.ID] = port
			_ = json.NewEncoder(w).Encode(port)
		case http.MethodDelete:
			delete(ports, strings.TrimPrefix(r.URL.Path, "/v1/ports/"))
			w.WriteHeader(http.StatusNoContent)
		}
	})}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	c := &vmController{
		uid: "guest", ctx: context.Background(), switchSocket: socket, vm: &vmm.VM{},
		networkInterfaces: []control.VMNetworkInterface{
			{NetworkConfig: virtio.NetworkConfig{Tap: "nat-tap", NAT: true, MAC: "02:00:00:00:00:02"}},
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap1", MAC: "02:00:00:00:00:01"}},
			{NetworkConfig: virtio.NetworkConfig{Tap: "tap2"}},
		},
	}
	return c, fail, func() int { mu.Lock(); defer mu.Unlock(); return len(ports) }
}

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
