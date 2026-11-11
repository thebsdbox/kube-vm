package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/pkg/diskimage"
)

func TestStartSSHAccessOptIn(t *testing.T) {
	for _, test := range []struct {
		name, prompt, user, home string
		flags                    []string
	}{
		{name: "user", flags: []string{"--ssh-access", "--ssh-user", "guest"}, user: "guest"},
		{name: "home", flags: []string{"--ssh-access", "--ssh-home", "/srv/guest"}, home: "/srv/guest"},
		{name: "prompt user", flags: []string{"--ssh-access"}, prompt: "guest", user: "guest"},
		{name: "prompt home", flags: []string{"--ssh-access"}, prompt: "/srv/guest", home: "/srv/guest"},
		{name: "disabled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetStartDisks(t)
			oldDial, oldPrompt := controlDial, sshAccessPrompter
			t.Cleanup(func() { controlDial, sshAccessPrompter = oldDial, oldPrompt })
			sshAccessPrompter = func() (string, error) {
				if test.prompt == "" {
					t.Fatal("unexpected SSH access prompt")
				}
				return test.prompt, nil
			}
			called := false
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				called = true
				if action != "start" {
					t.Fatal("unexpected action")
				}
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				var wire map[string]any
				if err := json.Unmarshal(raw, &wire); err != nil {
					t.Fatal(err)
				}
				access, err := diskimage.ParseSSHAccess(wire["ssh_access"])
				if err != nil {
					t.Fatal(err)
				}
				if test.name == "disabled" {
					if access != nil {
						t.Fatal("SSH access enabled without opt-in")
					}
				} else if access == nil || access.User != test.user || access.Home != test.home {
					t.Fatal("SSH target not sent correctly")
				}
				return control.Response{OK: true, UID: "vm"}, nil
			}
			cmd := newRootCmd()
			cmd.SetArgs(append([]string{"start", "--detach", "--base-disk", "base.ext4"}, test.flags...))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("start request not sent")
			}
		})
	}
}

func TestStartSSHAccessValidation(t *testing.T) {
	oldDial, oldPrompt := controlDial, sshAccessPrompter
	t.Cleanup(func() { controlDial, sshAccessPrompter = oldDial, oldPrompt })
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid SSH request reached daemon")
		return control.Response{}, nil
	}
	sshAccessPrompter = func() (string, error) { return "", errors.New("no terminal; specify a guest target") }
	for _, flags := range [][]string{
		{"--ssh-user", "guest"},
		{"--ssh-home", "/root"},
		{"--ssh-access", "--ssh-user", "guest", "--snapshot", "checkpoint", "--base-disk", "base"},
		{"--ssh-access", "--ssh-user", "guest"},
		{"--ssh-access", "--ssh-home", "relative", "--base-disk", "base"},
		{"--ssh-access", "--base-disk", "base"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			resetStartDisks(t)
			cmd := newRootCmd()
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs(append([]string{"start", "--detach"}, flags...))
			if err := cmd.Execute(); err == nil {
				t.Fatal("invalid SSH request accepted")
			}
		})
	}
}

func TestSSHUsesProvisionedVMIdentity(t *testing.T) {
	for _, test := range []struct {
		name, target, user, identity, wantUser, wantPrivate string
		provisioned                                         bool
	}{
		{name: "automatic", target: "vm", provisioned: true, wantUser: "guest", wantPrivate: "test-only-key"},
		{name: "explicit identity", target: "vm", provisioned: true, identity: "/tmp/custom-key", wantUser: "guest"},
		{name: "explicit user", target: "vm", provisioned: true, user: "other", wantUser: "other", wantPrivate: "test-only-key"},
		{name: "ordinary VM", target: "vm"},
		{name: "direct IP", target: "10.0.2.15"},
	} {
		t.Run(test.name, func(t *testing.T) {
			oldDial, oldRunner := controlDial, sshCommandRunner
			t.Cleanup(func() { controlDial, sshCommandRunner = oldDial, oldRunner })
			examines := 0
			controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
				if action == "list" {
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
				}
				if action != "examine" || test.target != "vm" {
					t.Fatal("unexpected daemon request")
				}
				examines++
				details := &control.VMDetails{NATGuestIP: "10.0.2.15", SSHPrivateKey: "test-only-key"}
				if test.provisioned {
					details.SSHUser = "guest"
				}
				return control.Response{OK: true, VM: details}, nil
			}
			called := false
			sshCommandRunner = func(invocation sshInvocation) error {
				called = true
				if invocation.Host != "10.0.2.15" || invocation.User != test.wantUser ||
					invocation.IdentityFile != test.identity || invocation.PrivateKey != test.wantPrivate {
					t.Fatal("incorrect SSH identity selection")
				}
				return nil
			}
			flags := []string{"ssh"}
			if test.user != "" {
				flags = append(flags, "--user", test.user)
			}
			if test.identity != "" {
				flags = append(flags, "--identity-file", test.identity)
			}
			cmd := newRootCmd()
			cmd.SetArgs(append(flags, test.target))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called || test.target == "vm" && examines != 1 || test.target != "vm" && examines != 0 {
				t.Fatal("SSH details must resolve exactly once for VM targets only")
			}
		})
	}
}

func TestTemplatePreservesSSHAccess(t *testing.T) {
	socket := startCatalogDaemon(t)
	access := map[string]any{"user": "guest", "home": "/home/guest"}
	if _, err := saveTemplate(socket, "SSH guest",
		map[string]any{"base_disk": "ubuntu.ext4", "ssh_access": access}); err != nil {
		t.Fatal(err)
	}
	templates, err := listTemplates(socket)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range templates {
		if item["name"] == "SSH guest" {
			if !reflect.DeepEqual(item["payload"].(map[string]any)["ssh_access"], access) {
				t.Fatal("saved template lost SSH access settings")
			}
			return
		}
	}
	t.Fatal("saved template not found")
}

func TestTemplateRejectsInvalidSSHAccess(t *testing.T) {
	for _, access := range []any{nil, true, map[string]any{}, map[string]any{"user": "guest", "private_key": "secret"}} {
		if _, err := saveTemplate(filepath.Join(t.TempDir(), "daemon.sock"), "template",
			map[string]any{"ssh_access": access}); err == nil || !strings.Contains(err.Error(), "ssh_access") {
			t.Fatalf("invalid SSH access was not rejected: %v", err)
		}
	}
}
