package automation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"kube-vm/control"
)

func testSSHServer(t *testing.T) (Step, control.VMDetails, string, <-chan string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	received := make(chan string, 10)
	config := &ssh.ServerConfig{PublicKeyCallback: func(metadata ssh.ConnMetadata, public ssh.PublicKey) (*ssh.Permissions, error) {
		if metadata.User() != "root" || !bytes.Equal(public.Marshal(), signer.PublicKey().Marshal()) {
			return nil, fmt.Errorf("wrong VM identity")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { conn.Close() })
				defer stop()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					for request := range requests {
						if request.Type != "exec" {
							request.Reply(false, nil)
							continue
						}
						var payload struct{ Command string }
						if err := ssh.Unmarshal(request.Payload, &payload); err != nil {
							request.Reply(false, nil)
							continue
						}
						received <- payload.Command
						request.Reply(true, nil)
						code := uint32(0)
						switch payload.Command {
						case "init":
							channel.Write([]byte("join --token example\n"))
						case "fail":
							channel.Stderr().Write([]byte("permission denied\n"))
							code = 7
						case "hang":
							for range requests {
							}
							channel.Close()
							continue
						default:
							channel.Write([]byte(payload.Command + "\n"))
						}
						channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
						channel.Close()
					}
				}
			}()
		}
	}()
	t.Cleanup(func() {
		cancel()
		listener.Close()
		wg.Wait()
	})
	_, portString, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portString)
	step := Step{Name: "control", User: "root", Port: port, AcceptNewHostKey: true, ReadyTimeoutSec: 1, CommandTimeoutSec: 1}
	vm := control.VMDetails{NATGuestIP: "127.0.0.1", SSHPrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}
	return step, vm, ssh.FingerprintSHA256(signer.PublicKey()), received
}

func TestSSHCommandsCaptureAndExitStatus(t *testing.T) {
	step, vm, fingerprint, received := testSSHServer(t)
	step.Commands = []Command{{Script: "init", Capture: "join"}, {Script: "{{control.join}}"}, {Script: "fail", Capture: "failed"}, {Script: "must-not-run"}}
	values := map[string]string{}
	var output []string
	err := executeSSH(context.Background(), step, "guest", vm, values, func(text string) error { output = append(output, text); return nil })
	if err == nil || !strings.Contains(err.Error(), "status 7") || values["control.join"] != "join --token example" || values["control.failed"] != "" {
		t.Fatalf("error=%v values=%v", err, values)
	}
	if len(output) != 4 || !strings.Contains(output[0], fingerprint) || !strings.Contains(output[3], "permission denied") {
		t.Fatalf("output=%v", output)
	}
	for _, expected := range []string{"init", "join --token example", "fail"} {
		if command := <-received; command != expected {
			t.Fatalf("command=%q want=%q", command, expected)
		}
	}
	select {
	case command := <-received:
		t.Fatalf("executed after failure: %s", command)
	default:
	}
}

func TestSSHHostKeyAndCancellation(t *testing.T) {
	step, vm, fingerprint, received := testSSHServer(t)
	step.Commands = []Command{{Script: "hostname"}}
	step.HostKey = "SHA256:wrong"
	if err := executeSSH(context.Background(), step, "guest", vm, map[string]string{}, func(string) error { return nil }); err == nil || !strings.Contains(err.Error(), "host key") {
		t.Fatalf("host key mismatch accepted: %v", err)
	}
	step.HostKey = fingerprint
	step.AcceptNewHostKey = false
	if err := executeSSH(context.Background(), step, "guest", vm, map[string]string{}, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	<-received
	step.Commands = []Command{{Script: "hang"}}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() {
		finished <- executeSSH(ctx, step, "guest", vm, map[string]string{}, func(string) error { return nil })
	}()
	<-received
	cancel()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("cancelled command reported success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not close SSH")
	}
}

func TestSSHReadinessAndCommandTimeout(t *testing.T) {
	step, vm, _, _ := testSSHServer(t)
	step.Commands = []Command{{Script: "hang"}}
	if err := executeSSH(context.Background(), step, "guest", vm, map[string]string{}, func(string) error { return nil }); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("command timeout failed: %v", err)
	}
	step.Host = "192.0.2.1"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := executeSSH(ctx, step, "guest", vm, map[string]string{}, func(string) error { return nil }); err == nil || !strings.Contains(err.Error(), "readiness") {
		t.Fatalf("readiness timeout failed: %v", err)
	}
	var output limitedOutput
	if n, err := output.Write(bytes.Repeat([]byte("x"), outputLimit)); n != outputLimit || err != nil {
		t.Fatalf("exact output limit rejected: %d %v", n, err)
	}
	if _, err := output.Write([]byte("x")); err == nil || output.Len() != outputLimit {
		t.Fatal("output limit not enforced")
	}
}
