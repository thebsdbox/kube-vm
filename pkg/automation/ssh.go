package automation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"kube-vm/control"
)

const outputLimit = 65536

type limitedOutput struct {
	bytes.Buffer
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > outputLimit-b.Len() {
		return 0, errors.New("SSH command output exceeds 64 KiB")
	}
	return b.Buffer.Write(p)
}

func executeSSH(ctx context.Context, step Step, uid string, vm control.VMDetails, values map[string]string, record func(string) error) error {
	host := vm.NATGuestIP
	if step.Host != "" {
		var err error
		host, err = expand(step.Host, values)
		if err != nil {
			return err
		}
	}
	if net.ParseIP(host) == nil {
		return errors.New("SSH requires a guest IP; set host for non-NAT guests")
	}
	values["vm.ip"] = host
	signer, err := ssh.ParsePrivateKey([]byte(vm.SSHPrivateKey))
	if err != nil {
		return fmt.Errorf("VM SSH identity: %w", err)
	}
	port := step.Port
	if port == 0 {
		port = 22
	}
	readySeconds := step.ReadyTimeoutSec
	if readySeconds == 0 {
		readySeconds = 300
	}
	readyCtx, cancel := context.WithTimeout(ctx, time.Duration(readySeconds)*time.Second)
	defer cancel()
	pinned := step.HostKey
	hostKeyMismatch := false
	config := &ssh.ClientConfig{
		User: step.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fingerprint := ssh.FingerprintSHA256(key)
			if pinned == "" && step.AcceptNewHostKey {
				pinned = fingerprint
			}
			if fingerprint != pinned {
				hostKeyMismatch = true
				return errors.New("SSH host key does not match")
			}
			return nil
		},
	}
	address := net.JoinHostPort(host, strconv.Itoa(port))
	var client *ssh.Client
	var lastErr error
	for {
		if err := readyCtx.Err(); err != nil {
			return fmt.Errorf("SSH readiness: %w (last error: %v)", err, lastErr)
		}
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(readyCtx, "tcp", address)
		if err == nil {
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			stop := context.AfterFunc(readyCtx, func() { conn.Close() })
			c, channels, requests, handshakeErr := ssh.NewClientConn(conn, address, config)
			stop()
			if handshakeErr == nil {
				conn.SetDeadline(time.Time{})
				client = ssh.NewClient(c, channels, requests)
				break
			}
			conn.Close()
			err = handshakeErr
		}
		lastErr = err
		if hostKeyMismatch {
			return err
		}
		select {
		case <-readyCtx.Done():
		case <-time.After(time.Second):
		}
	}
	defer client.Close()
	stopClient := context.AfterFunc(ctx, func() { client.Close() })
	defer stopClient()
	if err := record("SSH connected to " + address + " (" + pinned + ")"); err != nil {
		return err
	}
	timeout := step.CommandTimeoutSec
	if timeout == 0 {
		timeout = 600
	}
	for _, command := range step.Commands {
		if err := ctx.Err(); err != nil {
			return err
		}
		script, err := expand(command.Script, values)
		if err != nil {
			return err
		}
		commandCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		stop := context.AfterFunc(commandCtx, func() { client.Close() })
		session, err := client.NewSession()
		if err != nil {
			stop()
			cancel()
			return err
		}
		var stdout, stderr limitedOutput
		session.Stdout, session.Stderr = &stdout, &stderr
		err = session.Run(script)
		session.Close()
		stop()
		contextErr := commandCtx.Err()
		cancel()
		output := stdout.String()
		if stderr.Len() > 0 {
			output += "\n[stderr]\n" + stderr.String()
		}
		if err == nil && contextErr == nil && command.Capture != "" {
			values[step.Name+"."+command.Capture] = strings.TrimSpace(stdout.String())
		}
		if recordErr := record(output); recordErr != nil {
			return recordErr
		}
		if contextErr != nil {
			return fmt.Errorf("SSH command timeout/cancellation: %w", contextErr)
		}
		if err != nil {
			return fmt.Errorf("SSH command failed: %w", err)
		}
	}
	return nil
}
