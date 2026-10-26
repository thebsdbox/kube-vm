package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	sharedconfig "kube-vm-builder/pkg/config"
	"kube-vm/kubevm"
)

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
