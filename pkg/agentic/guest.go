package agentic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Guest runs commands inside an agent VM.
type Guest interface {
	// Run executes cmd with stdin and merged stdout/stderr, returning the
	// remote exit status. Cancelling ctx closes the session.
	Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error)
	// Shell opens an interactive PTY login shell.
	Shell(ctx context.Context, cols, rows int) (io.ReadWriteCloser, error)
	HostKey() string
	Close() error
}

// GuestDialer connects to a VM. pinned is the expected SHA256 host key
// fingerprint; an empty pin trusts and returns the first key presented.
type GuestDialer func(ctx context.Context, address, user string, privateKey []byte, pinned string) (Guest, error)

var errHostKeyMismatch = errors.New("SSH host key does not match the pinned fingerprint")

// DialSSH waits for the guest SSH server and authenticates with the VM key.
func DialSSH(ctx context.Context, address, user string, privateKey []byte, pinned string) (Guest, error) {
	signer, err := ssh.ParsePrivateKey(privateKey)
	if err != nil {
		return nil, fmt.Errorf("VM SSH identity: %w", err)
	}
	var mu sync.Mutex
	seen, mismatch := pinned, false
	config := &ssh.ClientConfig{
		User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, Timeout: 10 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			mu.Lock()
			defer mu.Unlock()
			fingerprint := ssh.FingerprintSHA256(key)
			if seen == "" {
				seen = fingerprint
			}
			if fingerprint != seen {
				mismatch = true
				return errHostKeyMismatch
			}
			return nil
		},
	}
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("SSH readiness: %w (last error: %v)", err, lastErr)
		}
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
		if err == nil {
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			c, channels, requests, handshakeErr := ssh.NewClientConn(conn, address, config)
			stop()
			if handshakeErr == nil {
				conn.SetDeadline(time.Time{})
				g := &sshGuest{client: ssh.NewClient(c, channels, requests), hostKey: seen, done: make(chan struct{})}
				go g.keepalive()
				return g, nil
			}
			conn.Close()
			err = handshakeErr
		}
		lastErr = err
		mu.Lock()
		failed := mismatch
		mu.Unlock()
		if failed {
			return nil, errHostKeyMismatch
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

type sshGuest struct {
	client  *ssh.Client
	hostKey string
	once    sync.Once
	done    chan struct{}
}

func (g *sshGuest) HostKey() string { return g.hostKey }

func (g *sshGuest) keepalive() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-g.done:
			return
		case <-ticker.C:
			if _, _, err := g.client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
				g.Close()
				return
			}
		}
	}
}

func (g *sshGuest) Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	session, err := g.client.NewSession()
	if err != nil {
		return -1, err
	}
	defer session.Close()
	if stdin != nil {
		session.Stdin = stdin
	}
	if out == nil {
		out = io.Discard
	}
	w := &lockedWriter{w: out}
	session.Stdout, session.Stderr = w, w
	stop := context.AfterFunc(ctx, func() {
		session.Signal(ssh.SIGTERM)
		session.Close()
	})
	defer stop()
	err = session.Run(cmd)
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return exit.ExitStatus(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (g *sshGuest) Shell(ctx context.Context, cols, rows int) (io.ReadWriteCloser, error) {
	session, err := g.client.NewSession()
	if err != nil {
		return nil, err
	}
	if cols <= 0 || cols > 1000 {
		cols = 120
	}
	if rows <= 0 || rows > 1000 {
		rows = 32
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400}
	if err := session.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		session.Close()
		return nil, err
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		return nil, err
	}
	reader, writer := io.Pipe()
	session.Stdout, session.Stderr = writer, writer
	if err := session.Shell(); err != nil {
		session.Close()
		return nil, err
	}
	go func() {
		session.Wait()
		writer.Close()
	}()
	shell := &shellConn{session: session, stdin: stdin, reader: reader}
	context.AfterFunc(ctx, func() { shell.Close() })
	return shell, nil
}

type shellConn struct {
	session *ssh.Session
	stdin   io.WriteCloser
	reader  *io.PipeReader
	once    sync.Once
}

func (s *shellConn) Read(p []byte) (int, error)  { return s.reader.Read(p) }
func (s *shellConn) Write(p []byte) (int, error) { return s.stdin.Write(p) }
func (s *shellConn) Close() error {
	s.once.Do(func() {
		s.stdin.Close()
		s.session.Close()
		s.reader.Close()
	})
	return nil
}

func (g *sshGuest) Close() error {
	g.once.Do(func() { close(g.done) })
	return g.client.Close()
}

func guestAddress(ip string) string { return net.JoinHostPort(ip, strconv.Itoa(22)) }
