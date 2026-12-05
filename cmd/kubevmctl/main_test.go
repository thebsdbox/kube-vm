package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"kube-vm/control"
	"kube-vm/kubevm"
	"kube-vm/pkg/guestconfig"
	"kube-vm/vmconfig"
)

func TestTemplateConfigRoundTrip(t *testing.T) {
	socketPath := startCatalogDaemon(t)
	payload := map[string]any{"mem": 2048, "cpu": 2, "kernel": "bzImage", "tap": "tap0"}

	stored, err := saveTemplate(socketPath, "ubuntu-k8s", payload)
	if err != nil {
		t.Fatalf("saveTemplate returned error: %v", err)
	}
	if stored["name"] != "ubuntu-k8s" {
		t.Fatalf("stored name = %q, want %q", stored["name"], "ubuntu-k8s")
	}
	if stored["source"] != "template" {
		t.Fatalf("stored source = %v, want template", stored["source"])
	}

	templates, err := listTemplates(socketPath)
	if err != nil {
		t.Fatalf("listTemplates returned error: %v", err)
	}
	if len(templates) != 2 {
		t.Fatalf("len(templates) = %d, want template and global default", len(templates))
	}
	if templates[0]["name"] != "ubuntu-k8s" {
		t.Fatalf("template[0].name = %q, want %q", templates[0]["name"], "ubuntu-k8s")
	}

	if err := deleteTemplate(socketPath, "ubuntu-k8s"); err != nil {
		t.Fatalf("deleteTemplate returned error: %v", err)
	}
	if templates, err = listTemplates(socketPath); err != nil {
		t.Fatalf("listTemplates after delete returned error: %v", err)
	} else if len(templates) != 1 || templates[0]["source"] != "global" {
		t.Fatalf("catalog after delete = %v, want only global default", templates)
	}
}

func startCatalogDaemon(t *testing.T) string {
	socket, _ := startCatalogDaemonWithWeb(t, false)
	return socket
}

func startCatalogDaemonWithWeb(t *testing.T, web bool) (string, string) {
	t.Helper()
	root := t.TempDir()
	opts := kubevm.DefaultOptions()
	opts.ServerMode = true
	opts.DataDir = filepath.Join(root, "data")
	opts.SocketPath = filepath.Join(root, "control.sock")
	opts.VMDir = filepath.Join(root, "data", "vms")
	opts.ImageDir = filepath.Join(root, "data", "images")
	opts.SnapshotDir = filepath.Join(root, "data", "snapshots")
	// Catalog tests need no memory encryption; avoid the host key store and the
	// process-wide manager, which can only be configured once.
	opts.MemoryKeyDir = ""
	url := ""
	if web {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		opts.WebPort = listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		url = fmt.Sprintf("http://127.0.0.1:%d/api/v1/configs/global", opts.WebPort)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- kubevm.Run(ctx, opts) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("daemon did not stop")
		}
		_ = vmconfig.ConfigureStorage("", "", "")
	})
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if resp, err := control.Dial(opts.SocketPath, "configs-list", nil); err == nil && resp.OK {
			if !web {
				return opts.SocketPath, url
			}
			client := &http.Client{Timeout: time.Second}
			if response, err := client.Get(url); err == nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return opts.SocketPath, url
				}
			}
		}
		select {
		case <-deadline:
			t.Fatal("daemon socket did not become ready")
		case <-tick.C:
		}
	}
}

func TestDaemonDiscoversBootArtifactsWithoutBootstrap(t *testing.T) {
	socket, configURL := startCatalogDaemonWithWeb(t, true)
	root := filepath.Join(filepath.Dir(socket), "data")
	path := filepath.Join(root, "unified-kernels", "new.efi")
	if err := os.WriteFile(path, []byte("asset"), 0600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Get(strings.TrimSuffix(configURL, "/configs/global") + "/boot/artifacts")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var got vmconfig.BootArtifacts
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := vmconfig.BootArtifacts{Kernels: []string{}, Ramdisks: []string{}, UnifiedKernels: []string{path}}
	if response.StatusCode != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("boot catalog: %d %+v, want %+v", response.StatusCode, got, want)
	}
}

func TestTemplateCatalogMatchesWebUIAndPromotesSavedConfig(t *testing.T) {
	socket, url := startCatalogDaemonWithWeb(t, true)
	client := &http.Client{Timeout: 2 * time.Second}
	for _, source := range []string{"saved", "template", "recent"} {
		data, _ := json.Marshal(map[string]any{
			"id": source + "-id", "name": source + "-config", "source": source,
			"payload": map[string]any{"kernel": "test-kernel", "mem": "2048", "cpu": "2"},
		})
		resp, err := client.Post(url, "application/json", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("save %s: HTTP %d", source, resp.StatusCode)
		}
	}
	assertParity := func() []map[string]any {
		t.Helper()
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			Configs []map[string]any `json:"configs"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		items, err := listTemplates(socket)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(items, body.Configs) {
			t.Fatalf("CLI catalog = %#v; web catalog = %#v", items, body.Configs)
		}
		return items
	}
	before := assertParity()
	if len(before) != 4 {
		t.Fatalf("catalog has %d records, want saved/template/recent/global", len(before))
	}
	var saved map[string]any
	for _, item := range before {
		if item["id"] == "saved-id" {
			saved = item
		}
	}
	resp, err := catalogRequest(socket, "config-promote", map[string]any{"id": "saved-id"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Config["source"] != "template" || resp.Config["id"] != saved["id"] || resp.Config["created_at"] != saved["created_at"] || !reflect.DeepEqual(resp.Config["payload"], saved["payload"]) {
		t.Fatalf("promotion changed identity/payload or lost source: %#v", resp.Config)
	}
	assertParity()
	// The GUI promotes by ID only, and replayed local-history imports must not
	// downgrade that template or replace its current boot settings.
	promoteURL := strings.TrimSuffix(url, "/global") + "/promote"
	httpResponse, err := client.Post(promoteURL, "application/json", strings.NewReader(`{"id":"recent-id"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = httpResponse.Body.Close()
	if httpResponse.StatusCode != http.StatusOK {
		t.Fatalf("GUI promotion: HTTP %d", httpResponse.StatusCode)
	}
	httpResponse, err = client.Post(url, "application/json", strings.NewReader(`{"id":"recent-id","name":"stale","source":"recent","import_only":true,"payload":{"kernel":"stale-kernel"}}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = httpResponse.Body.Close()
	if httpResponse.StatusCode != http.StatusOK {
		t.Fatalf("replayed migration: HTTP %d", httpResponse.StatusCode)
	}
	for _, item := range assertParity() {
		if item["id"] == "recent-id" && (item["source"] != "template" || item["payload"].(map[string]any)["kernel"] != "test-kernel") {
			t.Fatalf("migration overwrote promoted template: %#v", item)
		}
	}
	oldSocket := socketPath
	socketPath = socket
	t.Cleanup(func() { socketPath = oldSocket })
	cmd := newTemplateListCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"saved-config", "template-config", "recent-config", "Global Default"} {
		if !strings.Contains(output.String(), name) {
			t.Errorf("CLI omitted %q: %s", name, output.String())
		}
	}
	if !strings.Contains(output.String(), "TYPE") {
		t.Errorf("CLI must display source types: %s", output.String())
	}
	if strings.ContainsAny(output.String(), "\t\x1b") {
		t.Errorf("redirected CLI table must use aligned spaces without ANSI colours: %q", output.String())
	}
	if _, err := catalogRequest(socket, "config-delete", map[string]any{"id": "global-default"}); err == nil {
		t.Fatal("deleted global default")
	}
	if err := deleteTemplate(socket, "recent-config"); err != nil {
		t.Fatal(err)
	}
	if got := assertParity(); len(got) != 3 {
		t.Fatalf("catalog after delete = %#v", got)
	}
}

func TestTemplateStartPreservesBootSettingsWithUIDOverride(t *testing.T) {
	socket := startCatalogDaemon(t)
	if _, err := saveTemplate(socket, "boot", map[string]any{"kernel": "test-kernel", "mem": 2048, "cpu": 2}); err != nil {
		t.Fatal(err)
	}
	oldDial, oldSocket, oldUID, oldDetach := controlDial, socketPath, uid, detach
	t.Cleanup(func() { controlDial, socketPath, uid, detach = oldDial, oldSocket, oldUID, oldDetach })
	var started map[string]any
	controlDial = func(path, action string, payload map[string]any) (control.Response, error) {
		if action == "start" {
			started = payload
			return control.Response{OK: true, UID: "new-vm"}, nil
		}
		return control.Dial(path, action, payload)
	}
	socketPath = socket
	cmd := newTemplateStartCmd()
	cmd.SetArgs([]string{"boot", "--uid", "new-vm", "--detach"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if started["uid"] != "new-vm" || started["kernel"] != "test-kernel" || started["mem"] != float64(2048) || started["cpu"] != float64(2) {
		t.Fatalf("start payload = %#v", started)
	}
}

func TestTemplateStartMultipleInstancesUsesUIDSequence(t *testing.T) {
	socket := startCatalogDaemon(t)
	if _, err := saveTemplate(socket, "nginx", map[string]any{"kernel": "test-kernel"}); err != nil {
		t.Fatal(err)
	}
	oldDial, oldSocket, oldUID, oldDetach := controlDial, socketPath, uid, detach
	t.Cleanup(func() { controlDial, socketPath, uid, detach = oldDial, oldSocket, oldUID, oldDetach })
	var started []map[string]any
	controlDial = func(path, action string, payload map[string]any) (control.Response, error) {
		if action == "start" {
			started = append(started, payload)
			return control.Response{OK: true, UID: fmt.Sprint(payload["uid"])}, nil
		}
		return control.Dial(path, action, payload)
	}
	socketPath = socket
	cmd := newTemplateStartCmd()
	cmd.SetArgs([]string{"nginx", "--count", "3", "--detach"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(started) != 3 {
		t.Fatalf("launched %d VMs, want 3", len(started))
	}
	for i, req := range started {
		if req["uid"] != fmt.Sprintf("nginx-%d", i) {
			t.Fatalf("started[%d].uid = %v, want %q", i, req["uid"], fmt.Sprintf("nginx-%d", i))
		}
		if req["kernel"] != "test-kernel" {
			t.Fatalf("started[%d].kernel = %v, want %q", i, req["kernel"], "test-kernel")
		}
	}
}

func TestTemplateGuestConfigPerInstance(t *testing.T) {
	socket := startCatalogDaemon(t)
	if _, err := saveTemplate(socket, "web", map[string]any{"kernel": "test-kernel", "guest_config": map[string]any{"hostname": "web", "entrypoints": []any{[]any{"/sbin/init"}, []any{"/init"}}}}); err != nil {
		t.Fatal(err)
	}
	oldDial, oldSocket, oldUID, oldDetach := controlDial, socketPath, uid, detach
	t.Cleanup(func() { controlDial, socketPath, uid, detach = oldDial, oldSocket, oldUID, oldDetach })
	var started []map[string]any
	controlDial = func(path, action string, payload map[string]any) (control.Response, error) {
		if action == "start" {
			started = append(started, payload)
			return control.Response{OK: true, UID: fmt.Sprint(payload["uid"])}, nil
		}
		return control.Dial(path, action, payload)
	}
	socketPath = socket
	cmd := newTemplateStartCmd()
	cmd.SetArgs([]string{"web", "--count", "2", "--detach"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for i, req := range started {
		cfg, err := guestconfig.FromPayload(req["guest_config"])
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("web-%d", i); cfg.Hostname != want || len(cfg.Entrypoints) != 2 {
			t.Fatalf("started[%d] guest_config = %+v, want hostname %s with fallbacks", i, cfg, want)
		}
	}

	static := filepath.Join(t.TempDir(), "static.json")
	if err := os.WriteFile(static, []byte(`{"network":{"interfaces":[{"name":"eth0","mode":"static","addresses":["10.0.0.5/24"]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd = newTemplateStartCmd()
	cmd.SetArgs([]string{"web", "--count", "2", "--detach", "--guest-config", static})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "static addresses") {
		t.Fatalf("shared static guest_config error = %v", err)
	}
	if err := setGuestConfigPayload(map[string]any{"snapshot": "/x.snap"}, static); err == nil {
		t.Fatal("--guest-config accepted with a snapshot")
	}
}

func TestResolveSSHTargetUsesIPAddressDirectly(t *testing.T) {
	got, err := resolveSSHTarget("/tmp/unused.sock", "10.0.2.15", "")
	if err != nil {
		t.Fatalf("resolveSSHTarget returned error: %v", err)
	}
	if got != "10.0.2.15" {
		t.Fatalf("resolveSSHTarget = %q, want %q", got, "10.0.2.15")
	}
}

func TestResolveSSHTargetResolvesUIDToGuestIP(t *testing.T) {
	oldDial := controlDial
	controlDial = func(socketPath, action string, payload map[string]any) (control.Response, error) {
		if socketPath != "/tmp/kube-vm.sock" {
			t.Fatalf("socketPath = %q, want %q", socketPath, "/tmp/kube-vm.sock")
		}
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm-123"}}}, nil
		}
		if action != "examine" {
			t.Fatalf("action = %q, want %q", action, "examine")
		}
		if gotUID, _ := payload["uid"].(string); gotUID != "vm-123" {
			t.Fatalf("payload uid = %q, want %q", gotUID, "vm-123")
		}
		return control.Response{OK: true, VM: &control.VMDetails{NATGuestIP: "10.0.2.15"}}, nil
	}
	defer func() { controlDial = oldDial }()

	got, err := resolveSSHTarget("/tmp/kube-vm.sock", "vm-123", "root")
	if err != nil {
		t.Fatalf("resolveSSHTarget returned error: %v", err)
	}
	if got != "10.0.2.15" {
		t.Fatalf("resolveSSHTarget = %q, want %q", got, "10.0.2.15")
	}
}

func TestResolveSSHTargetRequiresGuestIPForUID(t *testing.T) {
	oldDial := controlDial
	controlDial = func(socketPath, action string, payload map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm-123"}}}, nil
		}
		return control.Response{OK: true, VM: &control.VMDetails{}}, nil
	}
	defer func() { controlDial = oldDial }()

	_, err := resolveSSHTarget("/tmp/kube-vm.sock", "vm-123", "")
	if err == nil || err.Error() != "vm vm-123 does not have a guest IP address" {
		t.Fatalf("resolveSSHTarget error = %v, want missing guest IP error", err)
	}
}

func TestSSHCommandBuildsInvocation(t *testing.T) {
	oldDial := controlDial
	oldRunner := sshCommandRunner
	controlDial = func(socketPath, action string, payload map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm-123"}}}, nil
		}
		return control.Response{OK: true, VM: &control.VMDetails{NATGuestIP: "10.0.2.15"}}, nil
	}
	var gotInvocation sshInvocation
	sshCommandRunner = func(invocation sshInvocation) error {
		gotInvocation = invocation
		return nil
	}
	defer func() {
		controlDial = oldDial
		sshCommandRunner = oldRunner
	}()

	cmd := newRootCmd()
	cmd.SetArgs([]string{"ssh", "-l", "root", "-p", "2222", "--insecure-ignore-host-key", "vm-123", "--", "echo", "ok"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}

	want := sshInvocation{Host: "10.0.2.15", User: "root", Port: 2222, Command: []string{"echo", "ok"}, IgnoreHostKey: true}
	if !reflect.DeepEqual(gotInvocation, want) {
		t.Fatalf("ssh invocation = %#v, want %#v", gotInvocation, want)
	}
}

func TestDefaultSSHAuthMethodsUsesIdentityFile(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_kubevm")
	privateKey, err := generateTestPrivateKeyPEM()
	if err != nil {
		t.Fatalf("generateTestPrivateKeyPEM returned error: %v", err)
	}
	if err := os.WriteFile(keyPath, []byte(privateKey), 0o600); err != nil {
		t.Fatalf("WriteFile returned error: %v", err)
	}

	methods, cleanup, err := defaultSSHAuthMethods(sshInvocation{IdentityFile: keyPath})
	if err != nil {
		t.Fatalf("defaultSSHAuthMethods returned error: %v", err)
	}
	if cleanup == nil {
		t.Fatal("defaultSSHAuthMethods returned nil cleanup")
	}
	if len(methods) == 0 {
		t.Fatal("defaultSSHAuthMethods returned no auth methods")
	}
	cleanup()
}

func TestGenerateVMSSHKeyPairProducesValidPair(t *testing.T) {
	privateKeyPEM, publicKeyPEM, err := generateVMSSHKeyPair()
	if err != nil {
		t.Fatalf("generateVMSSHKeyPair returned error: %v", err)
	}
	if privateKeyPEM == "" || publicKeyPEM == "" {
		t.Fatal("generateVMSSHKeyPair returned empty key material")
	}
	privateSigner, err := ssh.ParsePrivateKey([]byte(privateKeyPEM))
	if err != nil {
		t.Fatalf("ssh.ParsePrivateKey returned error: %v", err)
	}
	publicKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(publicKeyPEM))
	if err != nil {
		t.Fatalf("ssh.ParseAuthorizedKey returned error: %v", err)
	}
	if !reflect.DeepEqual(privateSigner.PublicKey().Marshal(), publicKey.Marshal()) {
		t.Fatal("generated public key does not match the private signer")
	}
}

func TestBuildDiskCmdDefaultsMatchMakeTarget(t *testing.T) {
	cmd := newBuildDiskCmd()
	flags := cmd.Flags()
	if got := flags.Lookup("tag").DefValue; got != "" {
		t.Fatalf("--tag default = %q, want empty", got)
	}
	if got := flags.Lookup("dockerfile").DefValue; got != "" {
		t.Fatalf("--dockerfile default = %q, want empty", got)
	}
	if got := flags.Lookup("disk-image").DefValue; got != "kube-vm-disk.img" {
		t.Fatalf("--disk-image default = %q, want %q", got, "kube-vm-disk.img")
	}
	if got := flags.Lookup("disk-size").DefValue; got != "2500M" {
		t.Fatalf("--disk-size default = %q, want %q", got, "2500M")
	}
	if got := flags.Lookup("mount-dir").DefValue; got != "" {
		t.Fatalf("--mount-dir default = %q, want empty (daemon-owned workspace)", got)
	}
	if got := flags.Lookup("disk-dir").DefValue; got != "disks" {
		t.Fatalf("--disk-dir default = %q, want client-local disks", got)
	}
}

func TestShellQuoteArgs(t *testing.T) {
	got := shellQuoteArgs([]string{"echo", "hello world", "it's", "safe"})
	want := "echo 'hello world' 'it'\"'\"'s' safe"
	if got != want {
		t.Fatalf("shellQuoteArgs = %q, want %q", got, want)
	}
}

func TestSSHRemoteCommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "single shell expression",
			args: []string{`GH_TOKEN=$(cat token.conf) copilot`},
			want: `GH_TOKEN=$(cat token.conf) copilot`,
		},
		{
			name: "single executable",
			args: []string{"uname"},
			want: "uname",
		},
		{
			name: "literal arguments",
			args: []string{"echo", "hello world", "it's", "$(cat token.conf)", ""},
			want: `echo 'hello world' 'it'"'"'s' '$(cat token.conf)' ''`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sshRemoteCommand(tt.args); got != tt.want {
				t.Fatalf("sshRemoteCommand = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSSHRemoteCommandShellExecution(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token.conf"), []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "remote assignment and command substitution",
			args: []string{`GH_TOKEN=$(cat token.conf) sh -c 'printf "%s" "$GH_TOKEN"'`},
			want: "test-token",
		},
		{
			name: "remote pipeline",
			args: []string{`printf '%s' hello | tr a-z A-Z`},
			want: "HELLO",
		},
		{
			name: "literal arguments stay literal",
			args: []string{"printf", "<%s>", "hello world", "it's", "$(cat token.conf)", "; exit 1", ""},
			want: "<hello world><it's><$(cat token.conf)><; exit 1><>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", sshRemoteCommand(tt.args))
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("remote shell failed: %v: %s", err, output)
			}
			if string(output) != tt.want {
				t.Fatalf("remote output = %q, want %q", output, tt.want)
			}
		})
	}
}

func TestResolveSSHPasswordUsesEnvironment(t *testing.T) {
	oldEnv, hadEnv := os.LookupEnv("KUBEVM_SSH_PASSWORD")
	oldPrompter := sshPasswordPrompter
	if err := os.Setenv("KUBEVM_SSH_PASSWORD", "secret"); err != nil {
		t.Fatalf("Setenv returned error: %v", err)
	}
	sshPasswordPrompter = func(invocation sshInvocation) (string, error) {
		t.Fatal("password prompter should not be called when KUBEVM_SSH_PASSWORD is set")
		return "", nil
	}
	defer func() {
		sshPasswordPrompter = oldPrompter
		if hadEnv {
			_ = os.Setenv("KUBEVM_SSH_PASSWORD", oldEnv)
		} else {
			_ = os.Unsetenv("KUBEVM_SSH_PASSWORD")
		}
	}()

	password, err := resolveSSHPassword(sshInvocation{User: "root", Host: "10.0.2.15"})
	if err != nil {
		t.Fatalf("resolveSSHPassword returned error: %v", err)
	}
	if password != "secret" {
		t.Fatalf("resolveSSHPassword = %q, want %q", password, "secret")
	}
}

func TestResolveSSHPasswordUsesPrompter(t *testing.T) {
	oldEnv, hadEnv := os.LookupEnv("KUBEVM_SSH_PASSWORD")
	oldPrompter := sshPasswordPrompter
	if err := os.Unsetenv("KUBEVM_SSH_PASSWORD"); err != nil {
		t.Fatalf("Unsetenv returned error: %v", err)
	}
	sshPasswordPrompter = func(invocation sshInvocation) (string, error) {
		if invocation.User != "root" || invocation.Host != "10.0.2.15" {
			t.Fatalf("invocation = %#v, want root@10.0.2.15", invocation)
		}
		return "prompted", nil
	}
	defer func() {
		sshPasswordPrompter = oldPrompter
		if hadEnv {
			_ = os.Setenv("KUBEVM_SSH_PASSWORD", oldEnv)
		} else {
			_ = os.Unsetenv("KUBEVM_SSH_PASSWORD")
		}
	}()

	password, err := resolveSSHPassword(sshInvocation{User: "root", Host: "10.0.2.15"})
	if err != nil {
		t.Fatalf("resolveSSHPassword returned error: %v", err)
	}
	if password != "prompted" {
		t.Fatalf("resolveSSHPassword = %q, want %q", password, "prompted")
	}
}

func TestApproveUnknownSSHHostUsesEnvironment(t *testing.T) {
	oldEnv, hadEnv := os.LookupEnv("KUBEVM_SSH_ACCEPT_NEW_HOSTS")
	oldPrompter := sshHostKeyPrompter
	if err := os.Setenv("KUBEVM_SSH_ACCEPT_NEW_HOSTS", "true"); err != nil {
		t.Fatalf("Setenv returned error: %v", err)
	}
	sshHostKeyPrompter = func(hostname string, key ssh.PublicKey) (bool, error) {
		t.Fatal("host key prompter should not be called when KUBEVM_SSH_ACCEPT_NEW_HOSTS is set")
		return false, nil
	}
	defer func() {
		sshHostKeyPrompter = oldPrompter
		if hadEnv {
			_ = os.Setenv("KUBEVM_SSH_ACCEPT_NEW_HOSTS", oldEnv)
		} else {
			_ = os.Unsetenv("KUBEVM_SSH_ACCEPT_NEW_HOSTS")
		}
	}()

	signer := mustNewTestSigner(t)
	accepted, err := approveUnknownSSHHost("10.0.2.15:22", signer.PublicKey())
	if err != nil {
		t.Fatalf("approveUnknownSSHHost returned error: %v", err)
	}
	if !accepted {
		t.Fatal("approveUnknownSSHHost = false, want true")
	}
}

func TestAppendKnownHostCreatesReusableEntry(t *testing.T) {
	knownHostsPath := t.TempDir() + "/known_hosts"
	signer := mustNewTestSigner(t)
	if err := appendKnownHost(knownHostsPath, "10.0.2.15:22", signer.PublicKey()); err != nil {
		t.Fatalf("appendKnownHost returned error: %v", err)
	}

	callback, err := knownhosts.New(knownHostsPath)
	if err != nil {
		t.Fatalf("knownhosts.New returned error: %v", err)
	}
	if err := callback("10.0.2.15:22", &net.TCPAddr{IP: net.ParseIP("10.0.2.15"), Port: 22}, signer.PublicKey()); err != nil {
		t.Fatalf("known hosts callback returned error: %v", err)
	}
}

func TestShouldIgnoreSSHHostKeyUsesEnvironment(t *testing.T) {
	oldEnv, hadEnv := os.LookupEnv("KUBEVM_SSH_IGNORE_HOST_KEY")
	if err := os.Setenv("KUBEVM_SSH_IGNORE_HOST_KEY", "true"); err != nil {
		t.Fatalf("Setenv returned error: %v", err)
	}
	defer func() {
		if hadEnv {
			_ = os.Setenv("KUBEVM_SSH_IGNORE_HOST_KEY", oldEnv)
		} else {
			_ = os.Unsetenv("KUBEVM_SSH_IGNORE_HOST_KEY")
		}
	}()

	if !shouldIgnoreSSHHostKey() {
		t.Fatal("shouldIgnoreSSHHostKey = false, want true")
	}
}

func generateTestPrivateKeyPEM() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
}

func mustNewTestSigner(t *testing.T) ssh.Signer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("rsa.GenerateKey returned error: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("ssh.NewSignerFromKey returned error: %v", err)
	}
	return signer
}
