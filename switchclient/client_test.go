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

func TestList(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "switch.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	response, status := `[]`, http.StatusOK
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/ports" {
			t.Errorf("unexpected list %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	for _, tc := range []struct {
		body   string
		status int
		count  int
		error  string
	}{
		{`[]`, 200, 0, ""},
		{`[{"id":"guest.eth0","interface":"tap0","mac":"02:00:00:00:00:01","ifindex":42,"cleanup_pending":true}]`, 200, 1, ""},
		{`{"error":"switch offline"}`, 503, 0, "HTTP 503: switch offline"},
		{`invalid`, 200, 0, "decode switch ports"},
		{strings.Repeat(" ", 128*1024+1), 200, 0, "exceeds 128 KiB"},
	} {
		response, status = tc.body, tc.status
		ports, err := List(context.Background(), socket)
		if tc.error != "" {
			if err == nil || !strings.Contains(err.Error(), tc.error) {
				t.Errorf("list error = %v, want %s", err, tc.error)
			}
		} else if err != nil || len(ports) != tc.count || ports == nil {
			t.Errorf("list = %+v, %v", ports, err)
		} else if tc.count > 0 && (!ports[0].CleanupPending || ports[0].IfIndex != 42) {
			t.Errorf("lost port details: %+v", ports)
		}
	}
	if _, err := List(context.Background(), ""); err == nil {
		t.Fatal("empty socket accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := List(ctx, socket); err == nil {
		t.Fatal("cancelled list succeeded")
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
