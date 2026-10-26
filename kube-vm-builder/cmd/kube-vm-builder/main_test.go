package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	sharedconfig "kube-vm-builder/pkg/config"
)

func TestServeRejectsWildcardWithoutValidTLSBeforeSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		tlsArgs    []string
	}{
		{name: "no TLS", want: "requires HTTPS"},
		{name: "certificate only", tlsArgs: []string{"--tls-cert=missing.pem"}, want: "both TLS certificate and key are required"},
		{name: "missing TLS files", tlsArgs: []string{"--tls-cert=missing.pem", "--tls-key=missing.key"}, want: "cannot load TLS certificate/key pair"},
		{name: "invalid TLS files", want: "cannot load TLS certificate/key pair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			dir, err := os.MkdirTemp(base, ".serve-validation-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			work := filepath.Join(dir, "work")
			socket := filepath.Join(dir, "builder.sock")
			cmd := newServe()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			args := []string{"--http=0.0.0.0:0", "--token=" + strings.Repeat("x", 32), "--work-dir=" + work, "--socket=" + socket}
			if tc.name == "invalid TLS files" {
				cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
				for _, path := range []string{cert, key} {
					if err := os.WriteFile(path, []byte("not a PEM file"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				args = append(args, "--tls-cert="+cert, "--tls-key="+key)
			}
			cmd.SetArgs(append(args, tc.tlsArgs...))
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup error = %v, want %q", err, tc.want)
			}
			for _, path := range []string{work, socket} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("startup touched %s before validation: %v", path, err)
				}
			}
		})
	}
}

func TestServeConfigurationPrecedence(t *testing.T) {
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
	dir, err := os.MkdirTemp(base, ".cli-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path, _ := filepath.Abs(filepath.Join(dir, "config.json"))
	if err := os.WriteFile(path, []byte(`{"builder":{"http":"","token":"configured","socket":"/configured.sock","max_size":"32M","signing_key":"/key","tls_cert":"/cert.pem","tls_key":"/key.pem"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, env, token, socket string
		flag                     bool
	}{
		{"config", "", "configured", "/configured.sock", false},
		{"env", "environment", "environment", "/configured.sock", false},
		{"empty-env", "", "", "/configured.sock", false},
		{"flag", "environment", "explicit", "/explicit.sock", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "config" {
				value, present := os.LookupEnv("KUBEVM_BUILDER_TOKEN")
				os.Unsetenv("KUBEVM_BUILDER_TOKEN")
				t.Cleanup(func() {
					if present {
						os.Setenv("KUBEVM_BUILDER_TOKEN", value)
					}
				})
			} else {
				t.Setenv("KUBEVM_BUILDER_TOKEN", tc.env)
			}
			root := newRoot()
			cmd, _, err := root.Find([]string{"serve"})
			if err != nil {
				t.Fatal(err)
			}
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				cert, keyPath := "/cert.pem", "/key.pem"
				if tc.flag {
					cert, keyPath = "", ""
				}
				for key, want := range map[string]string{"token": tc.token, "socket": tc.socket, "http": "", "max-size": "32M", "signing-key": "/key", "tls-cert": cert, "tls-key": keyPath} {
					got, _ := cmd.Flags().GetString(key)
					if got != want {
						t.Errorf("%s=%q want %q", key, got, want)
					}
				}
				return nil
			}
			args := []string{"serve", "--config", path}
			if tc.flag {
				args = append(args, "--token", "explicit", "--socket", "/explicit.sock", "--tls-cert=", "--tls-key=")
			}
			root.SetArgs(args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
