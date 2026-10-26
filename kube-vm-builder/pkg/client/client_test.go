package client

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm-builder/pkg/protocol"
)

func fakeClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	dir, err := os.MkdirTemp(".", "client-test-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: handler}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	c := New(path)
	t.Cleanup(c.Close)
	return c
}

func TestClientRequiresTerminalEventAndPropagatesErrors(t *testing.T) {
	for _, body := range []string{`{"type":"log","message":"partial"}` + "\n", `{"type":"error","message":"Docker failed"}` + "\n", "not JSON\n", `{"type":"unknown"}` + "\n"} {
		t.Run(body[:min(15, len(body))], func(t *testing.T) {
			c := fakeClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
			if _, err := c.Operate(context.Background(), protocol.Request{Action: "keygen"}, io.Discard); err == nil {
				t.Fatal("failed stream accepted")
			}
		})
	}
	c := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "{\"type\":\"log\",\"message\":\"live\"}\n{\"type\":\"result\",\"name\":\"disk\"}\n")
	})
	var logs bytes.Buffer
	result, err := c.Operate(context.Background(), protocol.Request{Action: "keygen"}, &logs)
	if err != nil || result.Name != "disk" || logs.String() != "live" {
		t.Fatalf("%+v %v %q", result, err, logs.String())
	}
}

func TestClientDownloadNoOverwriteAndPathEscape(t *testing.T) {
	c := fakeClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "image data") })
	dir := t.TempDir()
	if err := c.Download(context.Background(), "../escape", dir); err == nil {
		t.Fatal("path escape accepted")
	}
	if err := c.Download(context.Background(), "image.img", dir); err != nil {
		t.Fatal(err)
	}
	if err := c.Download(context.Background(), "image.img", dir); err == nil {
		t.Fatal("download overwrote output")
	}
	b, err := os.ReadFile(filepath.Join(dir, "image.img"))
	if err != nil || string(b) != "image data" {
		t.Fatal("output changed")
	}
}

func TestBuildCommandRejectsLegacyMount(t *testing.T) {
	dir := t.TempDir()
	cmd := NewBuildCommand(func() string { return filepath.Join(dir, "missing.sock") })
	cmd.SetArgs([]string{"--tag", "image", "--mount-dir", "/mnt"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "no longer supported") {
		t.Fatalf("legacy flag: %v", err)
	}
}
