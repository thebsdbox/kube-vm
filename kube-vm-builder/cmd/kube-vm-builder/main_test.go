package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	sharedconfig "kube-vm-builder/pkg/config"
)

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
