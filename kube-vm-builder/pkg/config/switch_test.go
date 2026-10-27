package config

import (
	"encoding/json"
	"testing"
)

func TestVMSwitchSocketConfig(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"kube_vm":{"switch_socket":"/run/kube-vm-switch/control.sock"}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	socket, ok := cfg.VMFlags()["switch-socket"].(*string)
	if !ok || *socket != "/run/kube-vm-switch/control.sock" {
		t.Fatalf("switch socket flag = %#v", cfg.VMFlags()["switch-socket"])
	}
}
