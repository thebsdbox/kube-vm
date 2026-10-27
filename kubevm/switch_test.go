package kubevm

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/vmm"
)

func TestRegisterSwitchVM(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var port struct {
			ID        string `json:"id"`
			Interface string `json:"interface"`
			MAC       string `json:"mac"`
		}
		if err := json.NewDecoder(r.Body).Decode(&port); err != nil {
			t.Error(err)
		}
		if port.ID != "guest.eth0" || port.Interface != "tap-guest" || port.MAC != "02:00:00:00:01:23" {
			t.Errorf("unexpected switch port: %+v", port)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": port.ID, "interface": port.Interface, "mac": port.MAC, "ifindex": 10})
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	vm := &vmController{uid: "guest", vm: &vmm.VM{}, tap: "tap-guest"}
	s := &vmServer{ctx: context.Background(), switchSocket: socket, vms: map[string]*vmController{"guest": vm}}
	port, err := s.RegisterSwitch("guest", "02:00:00:00:01:23")
	if err != nil || port.IfIndex != 10 {
		t.Fatalf("register switch: %+v, %v", port, err)
	}
	s.switchSocket = ""
	if _, err := s.RegisterSwitch("guest", port.MAC); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured switch accepted registration: %v", err)
	}
	s.switchSocket = socket
	vm.nat = true
	if _, err := s.RegisterSwitch("guest", port.MAC); err == nil || !strings.Contains(err.Error(), "without NAT") {
		t.Fatalf("NAT VM registered: %v", err)
	}
	vm.nat = false
	vm.vm = nil
	if _, err := s.RegisterSwitch("guest", port.MAC); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("stopped VM registered: %v", err)
	}
}
