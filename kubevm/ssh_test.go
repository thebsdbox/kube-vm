package kubevm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"kube-vm/pkg/diskimage"
	"kube-vm/vmconfig"
)

func TestSSHProvisioningRejectsUnsafeStarts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		uid     string
		payload map[string]any
	}{
		{"null", "test", map[string]any{"ssh_access": nil}},
		{"invalid", "test", map[string]any{"ssh_access": map[string]any{"user": "private\ncontents"}}},
		{"snapshot", "test", map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}, "snapshot": "snapshot"}},
		{"uid", "../escape", map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}}},
		{"no-storage", "test", map[string]any{"ssh_access": diskimage.SSHAccess{Home: "/root"}}},
		{"readonly", "test", map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}, "block": []string{"cow:/base?overlay=overlay:ro"}}},
		{"remote", "test", map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}, "block": []string{"https://example.com/disk?overlay=overlay"}}},
		{"multiple", "test", map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}, "block": []string{"cow:/base?overlay=one", "cow:/base?overlay=two"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &vmServer{ctx: context.Background(), provisionSSH: func(string, string, []diskimage.Entry, diskimage.SSHAccess, string) (string, error) {
				t.Fatal("unsafe request invoked SSH provisioner")
				return "", nil
			}}
			if _, err := s.Start(tc.uid, tc.payload); err == nil {
				t.Fatal("unsafe request accepted")
			} else if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "contents") {
				t.Fatal("request contents leaked")
			}
			if len(s.vms) != 0 || len(s.starting) != 0 {
				t.Fatal("failed request retained VM state")
			}
		})
	}
}

func TestSSHProvisioningUsesPublicKeyAndCleansAfterBuildFailure(t *testing.T) {
	dir := t.TempDir()
	overlay := filepath.Join(dir, "overlay")
	spec, err := vmconfig.EncodeCOWBlockSpec(filepath.Join(dir, "base"), overlay)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := &vmServer{ctx: context.Background(),
		provisionDisk: func(string, string, []diskimage.Entry) error {
			t.Fatal("SSH start used ordinary provisioner")
			return nil
		},
		provisionSSH: func(base, destination string, entries []diskimage.Entry, access diskimage.SSHAccess, public string) (string, error) {
			calls++
			if destination != overlay || len(entries) != 0 || access.Home != "/srv/guest" {
				t.Fatal("incorrect SSH provisioning inputs")
			}
			if _, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(public)); err != nil || len(rest) != 0 || strings.Contains(public, "PRIVATE") {
				t.Fatal("SSH provisioner did not receive only a public key")
			}
			if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("overlay precreated")
			}
			return "guest", os.WriteFile(destination, []byte("owned overlay"), 0o600)
		},
	}
	payload := map[string]any{"ssh_access": diskimage.SSHAccess{Home: "/srv/guest"}, "block": []string{spec}, "kernel": filepath.Join(dir, "missing-kernel")}
	if _, err := s.Start("test", payload); err == nil || strings.Contains(err.Error(), "provisioning") {
		t.Fatalf("expected post-provision config failure: %v", err)
	}
	if calls != 1 {
		t.Fatalf("SSH provisioner called %d times", calls)
	}
	if _, err := os.Stat(overlay); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed start retained overlay")
	}
	if _, exists := payload["ssh_access"]; !exists {
		t.Fatal("start mutated original request")
	}
}

func TestSSHProvisioningErrorIsSanitized(t *testing.T) {
	dir := t.TempDir()
	spec, err := vmconfig.EncodeCOWBlockSpec(filepath.Join(dir, "base"), filepath.Join(dir, "overlay"))
	if err != nil {
		t.Fatal(err)
	}
	s := &vmServer{ctx: context.Background(), provisionSSH: func(string, string, []diskimage.Entry, diskimage.SSHAccess, string) (string, error) {
		return "", errors.New("private guest account contents")
	}}
	_, err = s.Start("test", map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}, "block": []string{spec}})
	if err == nil || strings.Contains(err.Error(), "private") || len(s.starting) != 0 {
		t.Fatalf("SSH provisioning error was not sanitized/cleaned: %v", err)
	}
}

func TestSSHProvisioningMetadataAndOneShotConfig(t *testing.T) {
	private, public, err := generateVMSSHKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	controller := &vmController{sshUser: "guest", sshPrivateKey: private, sshPublicKey: public}
	details := vmDetailsFromSnapshot(controller.snapshot(time.Now()))
	if details.SSHUser != "guest" || details.SSHPrivateKey != private || details.SSHPublicKey != public {
		t.Fatal("SSH metadata was not exposed together")
	}
	signer, err := ssh.ParsePrivateKey([]byte(details.SSHPrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(details.SSHPublicKey))
	if err != nil || !bytes.Equal(signer.PublicKey().Marshal(), key.Marshal()) {
		t.Fatal("controller retained a private key that does not match its public key")
	}
	payload := map[string]any{"ssh_access": diskimage.SSHAccess{User: "root"}, "provision": provisionEntries(), "kernel": "kernel"}
	clean := withoutProvision(payload)
	if _, exists := clean["ssh_access"]; exists || len(clean) != 1 {
		t.Fatal("SSH provisioning was retained in copied config")
	}
	s := &vmServer{defaultStart: payload}
	if _, exists := s.defaultStartPayload()["ssh_access"]; exists {
		t.Fatal("SSH provisioning was retained in defaults")
	}
	if _, err := s.saveConfig(map[string]any{"name": "saved", "payload": map[string]any{"ssh_access": nil}}); err == nil {
		t.Fatal("null SSH access accepted in saved config")
	}
}

func TestSavedConfigSSHAccessPersists(t *testing.T) {
	for _, access := range []map[string]any{
		{"user": "ubuntu"},
		{"home": "/home/ubuntu"},
		{"user": "ubuntu", "home": "/home/ubuntu"},
	} {
		t.Run(fmt.Sprint(access), func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "configs.json")
			server := &vmServer{configsPath: configPath}
			saved, err := server.SaveConfig(map[string]any{
				"name": "SSH guest", "payload": map[string]any{
					"base_disk": "ubuntu.ext4", "ssh_access": access,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			reloaded := &vmServer{configsPath: configPath}
			configs := reloaded.Configs()
			if len(configs) != 1 || !reflect.DeepEqual(configs[0]["payload"].(map[string]any)["ssh_access"], access) {
				t.Fatalf("SSH access lost after reload: %#v", configs)
			}
			if _, err := reloaded.PromoteConfig(saved["id"].(string)); err != nil {
				t.Fatal(err)
			}
			configs = (&vmServer{configsPath: configPath}).Configs()
			if len(configs) != 1 || configs[0]["source"] != "template" || !reflect.DeepEqual(configs[0]["payload"].(map[string]any)["ssh_access"], access) {
				t.Fatalf("SSH access lost after promotion: %#v", configs)
			}
		})
	}
}

func TestSavedConfigRejectsInvalidSSHAccess(t *testing.T) {
	for _, access := range []any{
		nil, true, "ubuntu", map[string]any{},
		map[string]any{"user": "../invalid"},
		map[string]any{"home": "relative"},
		map[string]any{"user": "ubuntu", "private_key": "must not be saved"},
	} {
		server := &vmServer{configsPath: filepath.Join(t.TempDir(), "configs.json")}
		if _, err := server.SaveConfig(map[string]any{
			"name": "invalid", "payload": map[string]any{"ssh_access": access},
		}); err == nil {
			t.Fatalf("accepted invalid SSH access: %#v", access)
		}
		if len(server.Configs()) != 0 {
			t.Fatal("invalid configuration was persisted")
		}
	}
}
