package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
	"kube-vm/kubevm"
	"kube-vm/vmconfig"
)

func TestOldGeneratedConfigRestoresBaseDisksWithoutReset(t *testing.T) {
	dir, err := os.MkdirTemp(secureTestBase(t, "../.."), ".legacy-config-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.RemoveAll(dir)
		vmconfig.ConfigureStorage("", "", "")
	})
	oldImages := filepath.Join(dir, "images")
	canonical := filepath.Join(dir, "base-disks")
	for _, directory := range []string{oldImages, canonical} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "disk"), []byte("existing disk"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := sharedconfig.Config{Layout: &sharedconfig.Layout{DataDir: dir}, KubeVM: sharedconfig.VM{ImageDir: &oldImages}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, override := range []bool{false, true} {
		var opts kubevm.Options
		flags := flag.NewFlagSet("legacy", flag.ContinueOnError)
		flags.String("config", "", "")
		flags.StringVar(&opts.ImageDir, "image-dir", "", "")
		args := []string{"--config", path}
		if override {
			args = append(args, "--image-dir="+oldImages)
		}
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := configureOptions(flags, path, &opts); err != nil {
			t.Fatal(err)
		}
		want, wantLegacy, count := canonical, oldImages, 2
		if override {
			want, wantLegacy, count = oldImages, "", 1
		}
		if opts.ImageDir != want || opts.LegacyImageDir != wantLegacy {
			t.Fatalf("directory options: %+v", opts)
		}
		if err := vmconfig.ConfigureStorage("", opts.ImageDir, "", opts.LegacyImageDir); err != nil {
			t.Fatal(err)
		}
		disks, err := vmconfig.ListBaseDisks("")
		if err != nil || len(disks) != count {
			t.Fatalf("existing disks invisible: %v %v", disks, err)
		}
		unchanged, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(unchanged, data) {
			t.Fatal("configuration rewritten")
		}
	}
}

func TestConfigSubcommandsAndTLSStorageFlags(t *testing.T) {
	base, _ := os.Getwd()
	for {
		if _, err := sharedconfig.Load(filepath.Join(base, ".missing-config-test"), false, false); err == nil {
			break
		}
		if filepath.Dir(base) == base {
			t.Fatal("no secure test directory")
		}
		base = filepath.Dir(base)
	}
	dir, err := os.MkdirTemp(base, ".bootstrap-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "etc", "config.json")
	keyDir := filepath.Join(dir, "custom-memory-keys")
	args := []string{"init", "--config", path, "--data-dir", filepath.Join(dir, "data"), "--runtime-dir", filepath.Join(dir, "run"), "--memory-key-dir", keyDir}
	var out bytes.Buffer
	if err := runConfig(args, &out); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kernels", "ramdisks", "unified-kernels"} {
		info, err := os.Stat(filepath.Join(dir, "data", name))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("boot directory %q: %v, %v", name, info, err)
		}
	}
	kernel := filepath.Join(dir, "data", "kernels", "existing")
	if err := os.WriteFile(kernel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := sharedconfig.Load(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte(*cfg.KubeVM.WebToken)) || bytes.Contains(out.Bytes(), []byte(*cfg.Builder.Token)) {
		t.Fatal("credentials logged")
	}
	if cfg.KubeVM.MemoryKeyDir == nil || *cfg.KubeVM.MemoryKeyDir != keyDir {
		t.Fatal("init did not bind --memory-key-dir")
	}
	for _, explicit := range []bool{false, true} {
		opts := kubevm.DefaultOptions()
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		flags.String("config", "", "")
		flags.BoolVar(&opts.ServerMode, "server", false, "")
		flags.StringVar(&opts.SocketPath, "socket", "", "")
		flags.StringVar(&opts.WebHost, "web-host", "", "")
		flags.IntVar(&opts.WebPort, "web-port", 0, "")
		flags.StringVar(&opts.WebToken, "web-token", "", "")
		flags.StringVar(&opts.TLSCert, "tls-cert", "", "")
		flags.StringVar(&opts.TLSKey, "tls-key", "", "")
		flags.StringVar(&opts.VMDir, "vm-dir", "", "")
		flags.StringVar(&opts.ImageDir, "image-dir", "", "")
		flags.StringVar(&opts.SnapshotDir, "snapshot-dir", "", "")
		flags.StringVar(&opts.MemoryKeyDir, "memory-key-dir", "", "")
		args := []string{"--config", path}
		if explicit {
			args = append(args, "--tls-cert=", "--tls-key=", "--vm-dir=/override/vms", "--image-dir=/override/images", "--snapshot-dir=/override/snapshots", "--memory-key-dir=/override/keys")
		}
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := configureOptions(flags, path, &opts); err != nil {
			t.Fatal(err)
		}
		if opts.DataDir != filepath.Join(dir, "data") {
			t.Fatal("VM/image overrides changed the boot catalog root")
		}
		if explicit {
			if opts.TLSCert != "" || opts.TLSKey != "" || opts.VMDir != "/override/vms" || opts.ImageDir != "/override/images" || opts.SnapshotDir != "/override/snapshots" || opts.MemoryKeyDir != "/override/keys" {
				t.Fatal("explicit flags lost")
			}
		} else if opts.TLSCert != *cfg.KubeVM.TLSCert || opts.TLSKey != *cfg.KubeVM.TLSKey || opts.VMDir != *cfg.KubeVM.VMDir || opts.ImageDir != *cfg.KubeVM.ImageDir || opts.SnapshotDir != *cfg.KubeVM.SnapshotDir || opts.MemoryKeyDir != keyDir {
			t.Fatal("configuration paths lost")
		}
	}
	if err := runConfig([]string{"reset", "--config", path}, &out); err == nil {
		t.Fatal("reset missing confirmation accepted")
	}
	if err := runConfig([]string{"reset", "--config", path, "--force"}, &out); err != nil {
		t.Fatal(err)
	}
	resetConfig, err := sharedconfig.Load(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if resetConfig.KubeVM.MemoryKeyDir == nil || *resetConfig.KubeVM.MemoryKeyDir != keyDir {
		t.Fatal("reset lost memory key directory")
	}
	if data, err := os.ReadFile(kernel); err != nil || string(data) != "keep" {
		t.Fatal("reset did not preserve the boot files")
	}
	if err := runConfig([]string{"reset", "--config", path, "--force", "--memory-key-dir", keyDir + "-other"}, &out); err == nil {
		t.Fatal("reset accepted memory key relocation")
	}
	if err := runConfig([]string{"reset", "--config", path, "--force", "--memory-key-dir", keyDir}, &out); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--help"}, {"reset", "--help"}, {"--help"}} {
		if err := runConfig(args, &out); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"delete"}, {"init", "unexpected"}, {"reset", "--bad-flag"}} {
		if err := runConfig(args, &out); err == nil {
			t.Fatal("invalid arguments accepted")
		}
	}
}

func TestStandaloneBlockIOFlags(t *testing.T) {
	for _, args := range [][]string{nil, {"run", "--io-uring-block", "--io-uring-queue-depth", "64"}} {
		opts := kubevm.DefaultOptions()
		flags := flag.NewFlagSet("kube-vm", flag.ContinueOnError)
		registerBlockIOFlags(flags, &opts)
		if err := flags.Parse(standaloneArgs(args)); err != nil {
			t.Fatal(err)
		}
		wantEnabled, wantDepth := len(args) > 0, 32
		if wantEnabled {
			wantDepth = 64
		}
		if opts.IOUring != wantEnabled || opts.IOUringQueueDepth != wantDepth {
			t.Fatalf("options = (%v, %d), want (%v, %d)", opts.IOUring, opts.IOUringQueueDepth, wantEnabled, wantDepth)
		}
	}
}

func TestStandaloneArgsIgnoresLeadingStartVerb(t *testing.T) {
	got := standaloneArgs([]string{"start", "--mem", "2048", "--cpu", "4"})
	want := []string{"--mem", "2048", "--cpu", "4"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("standaloneArgs() = %#v, want %#v", got, want)
	}
}

func TestConfigurationAndExplicitFlags(t *testing.T) {
	base, _ := os.Getwd()
	for {
		if _, err := sharedconfig.Load(filepath.Join(base, ".missing-config-test"), false, false); err == nil {
			break
		}
		if filepath.Dir(base) == base {
			t.Fatal("no secure test directory")
		}
		base = filepath.Dir(base)
	}
	dir, err := os.MkdirTemp(base, ".config-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path, _ := filepath.Abs(filepath.Join(dir, "config.json"))
	if err := os.WriteFile(path, []byte(`{"kube_vm":{"server":true,"socket":"/configured.sock","web_host":"127.0.0.2","web_port":9090,"web_token":"configured"},"builder":{"enabled":true,"socket":"/builder.sock"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{false, true} {
		opts := kubevm.DefaultOptions()
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		flags.String("config", "", "")
		flags.BoolVar(&opts.ServerMode, "server", false, "")
		flags.StringVar(&opts.SocketPath, "socket", opts.SocketPath, "")
		flags.StringVar(&opts.WebHost, "web-host", opts.WebHost, "")
		flags.IntVar(&opts.WebPort, "web-port", opts.WebPort, "")
		flags.StringVar(&opts.WebToken, "web-token", opts.WebToken, "")
		args := []string{"--config", path}
		if explicit {
			args = append(args, "--web-port=0", "--web-token=", "--server=false", "--socket=/explicit.sock")
		}
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := configureOptions(flags, path, &opts); err != nil {
			t.Fatal(err)
		}
		if opts.BuilderSocket != "/builder.sock" || opts.WebHost != "127.0.0.2" {
			t.Fatalf("%+v", opts)
		}
		if explicit {
			if opts.ServerMode || opts.WebPort != 0 || opts.WebToken != "" || opts.SocketPath != "/explicit.sock" {
				t.Fatalf("flags lost: %+v", opts)
			}
		} else if !opts.ServerMode || opts.WebPort != 9090 || opts.WebToken != "configured" || opts.SocketPath != "/configured.sock" {
			t.Fatalf("config lost: %+v", opts)
		}
	}
}

func TestStandaloneArgsLeavesFlagsAlone(t *testing.T) {
	got := standaloneArgs([]string{"--mem", "2048", "--cpu", "4"})
	want := []string{"--mem", "2048", "--cpu", "4"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("standaloneArgs() = %#v, want %#v", got, want)
	}
}

func TestStandaloneAliasesPreserveConfig(t *testing.T) {
	for _, alias := range []string{"start", "run", "boot"} {
		want := []string{"--config", "/etc/kube-vm/config.json", "--server"}
		if got := standaloneArgs(append([]string{alias}, want...)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v", alias, got)
		}
	}
}

// secureTestBase returns preferred, or the user's home directory, when its
// ancestors pass the protected-configuration checks (which reject group or
// world writable directories such as /tmp and some shared checkouts).
func secureTestBase(t *testing.T, preferred string) string {
	t.Helper()
	candidates := []string{preferred}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, home)
	}
	for _, candidate := range candidates {
		candidate, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if _, err := sharedconfig.Load(filepath.Join(candidate, ".secure-test-probe"), false, false); err == nil {
			return candidate
		}
	}
	t.Skip("no directory with operator-owned, non-writable ancestors for protected configuration tests")
	return ""
}
