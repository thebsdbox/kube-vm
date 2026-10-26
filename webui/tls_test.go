package webui

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	sharedconfig "kube-vm-builder/pkg/config"
)

func TestServeGeneratedTLS(t *testing.T) {
	base, _ := os.Getwd()
	dir, err := os.MkdirTemp(filepath.Dir(base), ".web-tls-")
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
	reserve, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reserve.Addr().String()
	reserve.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	svc := Service{TLSCert: *cfg.KubeVM.TLSCert, TLSKey: *cfg.KubeVM.TLSKey, BaseDisks: func() []string { return []string{} }}
	go func() { done <- Serve(ctx, addr, svc, *cfg.KubeVM.WebToken) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("TLS server did not stop")
		}
	}()
	cert, err := os.ReadFile(*cfg.KubeVM.TLSCert)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cert)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	defer client.CloseIdleConnections()
	url := "https://" + addr + "/api/v1/disks/base"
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
	req.Header.Set("Authorization", "Bearer "+*cfg.KubeVM.WebToken)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated TLS API status: %d", resp.StatusCode)
	}
	if err := Serve(ctx, addr, Service{TLSCert: *cfg.KubeVM.TLSCert}, ""); err == nil {
		t.Fatal("incomplete TLS configuration accepted")
	}
}
