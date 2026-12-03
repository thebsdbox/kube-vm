package guestconfig

import (
	"io"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestFromPayloadNormalizes(t *testing.T) {
	cfg, err := FromPayload(map[string]any{
		"hostname":   " web-1 ",
		"root":       "/dev/vda",
		"entrypoint": []any{"/bin/sh", "-c", "echo hi there"},
		"network": map[string]any{
			"interfaces": []any{
				map[string]any{"name": "eth0", "mac": "02:AA:BB:CC:DD:EE", "mode": "Static", "addresses": []any{"192.168.10.5/24", "fd00::5/64"}, "gateway": "192.168.10.1", "mtu": 1400},
				map[string]any{"name": "eth1", "mode": "dhcp"},
			},
			"nameservers": []any{"1.1.1.1", "2606:4700:4700::1111"},
			"search":      []any{"example.com."},
		},
		"params": map[string]any{"ginit.resize_root": "0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Version:    1,
		Hostname:   "web-1",
		Root:       "/dev/vda",
		Entrypoint: []string{"/bin/sh", "-c", "echo hi there"},
		Network: &Network{
			Interfaces: []Interface{
				{Name: "eth0", MAC: "02:aa:bb:cc:dd:ee", Mode: ModeStatic, Addresses: []string{"192.168.10.5/24", "fd00::5/64"}, Gateway: "192.168.10.1", MTU: 1400},
				{Name: "eth1", Mode: ModeDHCP},
			},
			Nameservers: []string{"1.1.1.1", "2606:4700:4700::1111"},
			Search:      []string{"example.com"},
		},
		Params: map[string]string{"ginit.resize_root": "0"},
	}
	if diff := cmp.Diff(want, cfg); diff != "" {
		t.Fatalf("config mismatch (-want +got):\n%s", diff)
	}
}

func TestFromPayloadEmpty(t *testing.T) {
	for _, value := range []any{nil, "", "  "} {
		cfg, err := FromPayload(value)
		if err != nil || cfg != nil {
			t.Fatalf("FromPayload(%q) = %v, %v; want nil, nil", value, cfg, err)
		}
	}
	cfg, err := FromPayload(`{"network":{"interfaces":[]}}`)
	if err != nil || cfg.Network != nil {
		t.Fatalf("empty network should be dropped, got %+v, %v", cfg, err)
	}
}

func TestFromPayloadRejects(t *testing.T) {
	tests := map[string]string{
		"unknown field":       `{"hostnme":"x"}`,
		"future version":      `{"version":2}`,
		"bad hostname":        `{"hostname":"bad_host"}`,
		"relative root":       `{"root":"dev/vda"}`,
		"relative entrypoint": `{"entrypoint":["sh"]}`,
		"bad mode":            `{"network":{"interfaces":[{"name":"eth0","mode":"auto"}]}}`,
		"unnamed interface":   `{"network":{"interfaces":[{"mode":"dhcp"}]}}`,
		"static no address":   `{"network":{"interfaces":[{"name":"eth0","mode":"static"}]}}`,
		"address without /":   `{"network":{"interfaces":[{"name":"eth0","mode":"static","addresses":["10.0.0.2"]}]}}`,
		"dhcp with address":   `{"network":{"interfaces":[{"name":"eth0","mode":"dhcp","addresses":["10.0.0.2/24"]}]}}`,
		"gateway family":      `{"network":{"interfaces":[{"name":"eth0","mode":"static","addresses":["10.0.0.2/24"],"gateway":"fd00::1"}]}}`,
		"bad mtu":             `{"network":{"interfaces":[{"name":"eth0","mode":"dhcp","mtu":20}]}}`,
		"duplicate name":      `{"network":{"interfaces":[{"name":"eth0","mode":"dhcp"},{"name":"eth0","mode":"none"}]}}`,
		"bad nameserver":      `{"network":{"nameservers":["dns.example"]}}`,
		"too many dns":        `{"network":{"nameservers":["1.1.1.1","1.0.0.1","8.8.8.8","8.8.4.4"]}}`,
		"reserved param":      `{"params":{"ginit.config_port":"1"}}`,
		"typed param":         `{"params":{"hostname":"x"}}`,
		"param control":       `{"params":{"ginit.vtpm":"a\nb"}}`,
		"trailing object":     `{} {}`,
		"not an object":       `[]`,
	}
	for name, doc := range tests {
		t.Run(name, func(t *testing.T) {
			if cfg, err := FromPayload(doc); err == nil {
				t.Fatalf("FromPayload(%s) = %+v, want error", doc, cfg)
			}
		})
	}
}

func TestServiceWritesDocument(t *testing.T) {
	service, err := Service(&Config{Hostname: "vm", Network: &Network{Interfaces: []Interface{{Name: "eth0", Mode: "DHCP"}}}})
	if err != nil {
		t.Fatal(err)
	}
	host, guest := net.Pipe()
	go service(host)
	got, err := io.ReadAll(guest)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":1,"hostname":"vm","network":{"interfaces":[{"name":"eth0","mode":"dhcp"}]}}` + "\n"
	if string(got) != want {
		t.Fatalf("document = %q, want %q", got, want)
	}
	if _, err := Decode(strings.NewReader(string(got))); err != nil {
		t.Fatalf("served document does not round-trip: %v", err)
	}
}

func TestCloneIsDeep(t *testing.T) {
	orig := &Config{Entrypoint: []string{"/a"}, Params: map[string]string{"k": "v"}, Network: &Network{Interfaces: []Interface{{Name: "eth0", Mode: ModeStatic, Addresses: []string{"10.0.0.2/24"}}}}}
	clone := orig.Clone()
	clone.Entrypoint[0], clone.Params["k"] = "/b", "x"
	clone.Network.Interfaces[0].Addresses[0] = "10.0.0.3/24"
	if orig.Entrypoint[0] != "/a" || orig.Params["k"] != "v" || orig.Network.Interfaces[0].Addresses[0] != "10.0.0.2/24" {
		t.Fatalf("Clone shares state with original: %+v", orig)
	}
}

func TestEntrypointFallbacks(t *testing.T) {
	cfg, err := FromPayload(map[string]any{"entrypoints": []any{[]any{"/sbin/init"}, []any{}, []any{"/bin/sh", "-l"}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"/sbin/init"}, {"/bin/sh", "-l"}}; !reflect.DeepEqual(cfg.Entrypoints, want) {
		t.Fatalf("Entrypoints = %q, want %q", cfg.Entrypoints, want)
	}
	clone := cfg.Clone()
	clone.Entrypoints[0][0] = "/changed"
	if cfg.Entrypoints[0][0] != "/sbin/init" {
		t.Fatal("Clone shares entrypoint fallbacks")
	}
	for _, bad := range []any{
		[]any{[]any{"init"}},
		[]any{[]any{"/a"}, []any{"/b"}, []any{"/c"}, []any{"/d"}, []any{"/e"}, []any{"/f"}, []any{"/g"}, []any{"/h"}, []any{"/i"}},
	} {
		if _, err := FromPayload(map[string]any{"entrypoints": bad}); err == nil {
			t.Fatalf("accepted entrypoints %v", bad)
		}
	}
	if _, err := FromPayload(map[string]any{"params": map[string]any{"ginit.entrypoints": "/init"}}); err == nil {
		t.Fatal("accepted ginit.entrypoints as a param")
	}
}

func TestForInstance(t *testing.T) {
	cfg, err := FromPayload(map[string]any{"hostname": "web.example.com", "network": map[string]any{"interfaces": []any{map[string]any{"name": "eth0", "mode": "none"}}}})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := cfg.ForInstance("2")
	if err != nil {
		t.Fatal(err)
	}
	if instance.Hostname != "web-2.example.com" || cfg.Hostname != "web.example.com" {
		t.Fatalf("hostnames = %q (instance), %q (original)", instance.Hostname, cfg.Hostname)
	}
	if !cfg.HasNonDHCPInterfaces() || cfg.HasStaticAddresses() {
		t.Fatal("interface mode helpers are wrong for a link-only interface")
	}
	static, err := FromPayload(map[string]any{"network": map[string]any{"interfaces": []any{map[string]any{"name": "eth0", "mode": "static", "addresses": []any{"10.0.0.5/24"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := static.ForInstance("1"); err == nil || !strings.Contains(err.Error(), "static addresses") {
		t.Fatalf("ForInstance(static) error = %v", err)
	}
}
