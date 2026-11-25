package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	sharedconfig "kube-vm-builder/pkg/config"
)

func TestServeGeneratedTLS(t *testing.T) {
	dir, err := os.MkdirTemp(secureTestBase(t, "../../.."), ".builder-tls-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	o := sharedconfig.BootstrapOptions{ConfigPath: filepath.Join(dir, "etc", "config.json"), DataDir: filepath.Join(dir, "data"), RuntimeDir: filepath.Join(dir, "run")}
	if err := sharedconfig.Bootstrap(o); err != nil {
		t.Fatal(err)
	}
	cfg, err := sharedconfig.Load(o.ConfigPath, true, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBEVM_BUILDER_TOKEN", *cfg.Builder.Token)
	reserve, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reserve.Addr().String()
	reserve.Close()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	root := newRoot()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"serve", "--config", o.ConfigPath, "--http", net.JoinHostPort("0.0.0.0", port)})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("TLS builder did not stop")
		}
	}()
	cert, err := os.ReadFile(*cfg.Builder.TLSCert)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cert)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	defer client.CloseIdleConnections()
	url := "https://" + addr + "/api/artifacts/missing"
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unauthenticated API status: %d", resp.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+*cfg.Builder.Token)
	req.Header.Set("Origin", "https://"+addr)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("authenticated same-origin TLS API status: %d", resp.StatusCode)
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
