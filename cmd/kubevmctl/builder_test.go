package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
)

func TestBuilderHandoffUsesSeparateSocketAndClientDockerfileContents(t *testing.T) {
	dir, err := os.MkdirTemp(".", "handoff-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var got protocol.Request
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/operate" {
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
				http.Error(w, "bad JSON", 400)
				return
			}
			io.WriteString(w, "{\"type\":\"log\",\"message\":\"live Docker log\\n\"}\n{\"type\":\"result\",\"name\":\"guest.img\",\"signed\":true}\n")
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/artifacts/guest.img") {
			t.Errorf("unexpected download %s", r.URL.Path)
		}
		io.WriteString(w, "artifact bytes")
	})}
	go server.Serve(listener)
	defer server.Close()
	dockerfile := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(dockerfile, []byte("FROM scratch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "downloads")
	root := newRootCmd()
	var logs bytes.Buffer
	root.SetOut(&logs)
	root.SetErr(&logs)
	root.SetArgs([]string{"--socket", filepath.Join(dir, "not-vm.sock"), "--builder-socket", socket, "build-disk", "--tag", "guest:latest", "--dockerfile", dockerfile, "--disk-image", "guest.img", "--disk-size", "32M", "--disk-dir", output, "--sign", "--no-cache"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if got.Action != "build" || got.Dockerfile != "FROM scratch\n" || got.Name != "guest.img" || !got.Sign || !got.NoCache || got.Size != "32M" {
		t.Fatalf("request: %+v", got)
	}
	if strings.Contains(got.Dockerfile, dir) {
		t.Fatal("client path sent instead of contents")
	}
	if !strings.Contains(logs.String(), "live Docker log") {
		t.Fatal("live logs not forwarded")
	}
	for _, suffix := range []string{"", ".manifest", ".sig"} {
		b, err := os.ReadFile(filepath.Join(output, "guest.img"+suffix))
		if err != nil || string(b) != "artifact bytes" {
			t.Fatalf("download %s: %q %v", suffix, b, err)
		}
	}
}

func TestBuilderImageCommandsForward(t *testing.T) {
	dir, err := os.MkdirTemp(".", "sign-handoff-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request protocol.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		actions = append(actions, request.Action)
		if request.Action == "sign" && request.Name != "guest.img" {
			t.Error("wrong artifact")
		}
		json.NewEncoder(w).Encode(protocol.Event{Type: "result", Name: request.Name, Signed: request.Action == "sign", PublicKey: "public-only"})
	})}
	go server.Serve(listener)
	defer server.Close()
	for _, args := range [][]string{{"image", "keygen"}, {"image", "sign", "guest.img"}} {
		root := newRootCmd()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs(append([]string{"--builder-socket", socket}, args...))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(actions, ",") != "keygen,sign" {
		t.Fatalf("actions %v", actions)
	}
}
