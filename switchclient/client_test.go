package switchclient

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegister(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ports" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var port Port
		if err := json.NewDecoder(r.Body).Decode(&port); err != nil {
			t.Errorf("decode registration: %v", err)
		}
		if port.ID != "vm-123.eth0" || port.Interface != "tap0" || port.MAC != "02:00:00:00:01:23" {
			t.Errorf("unexpected registration: %+v", port)
		}
		port.IfIndex = 42
		_ = json.NewEncoder(w).Encode(port)
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()

	port, err := Register(context.Background(), socket, Port{ID: "vm-123.eth0", Interface: "tap0", MAC: "02:00:00:00:01:23"})
	if err != nil || port.IfIndex != 42 {
		t.Fatalf("register: %+v, %v", port, err)
	}
}

func TestRegisterRejectsInvalidInputAndSwitchErrors(t *testing.T) {
	for _, port := range []Port{
		{ID: "../bad", Interface: "tap0", MAC: "02:00:00:00:01:23"},
		{ID: "vm.eth0", Interface: "tap0", MAC: "01:00:00:00:00:01"},
		{ID: "vm.eth0", Interface: "tap0", MAC: "00:00:00:00:00:00"},
		{ID: "vm.eth0", Interface: "", MAC: "02:00:00:00:01:23"},
	} {
		if _, err := Register(context.Background(), "/missing/socket", port); err == nil || strings.Contains(err.Error(), "dial") {
			t.Fatalf("invalid input sent to socket: %+v, %v", port, err)
		}

	}

	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"MAC is already registered"}`))
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	_, err = Register(context.Background(), socket, Port{ID: "vm.eth0", Interface: "tap0", MAC: "02:00:00:00:01:23"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 409: MAC is already registered") {
		t.Fatalf("switch conflict: %v", err)
	}
}

func TestRemove(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/ports/guest.eth1" {
			t.Errorf("unexpected removal %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	if err := Remove(context.Background(), socket, "guest.eth1"); err != nil {
		t.Fatal(err)
	}
	if err := Remove(context.Background(), socket, "../bad"); err == nil {
		t.Fatal("invalid port ID was accepted")
	}
}
