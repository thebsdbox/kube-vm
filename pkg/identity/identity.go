package identity

import (
	"bufio"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/term"
)

type Invocation struct {
	Host          string
	User          string
	Port          int
	Command       []string
	IdentityFile  string
	PrivateKey    string
	IgnoreHostKey bool
}

func DefaultAuthMethods(inv Invocation) ([]ssh.AuthMethod, func(), error) {
	methods := make([]ssh.AuthMethod, 0, 8)
	cleanups := make([]func(), 0, 1)
	passwordProvider := NewPasswordProvider(inv)

	if agentSock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK")); agentSock != "" {
		agentConn, err := net.Dial("unix", agentSock)
		if err == nil {
			agentClient := agent.NewClient(agentConn)
			methods = append(methods, ssh.PublicKeysCallback(agentClient.Signers))
			cleanups = append(cleanups, func() { _ = agentConn.Close() })
		}
	}

	for _, keySpec := range IdentityKeySources(inv) {
		signer, err := ParseKeySpec(keySpec)
		if err != nil {
			continue
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}

	for _, path := range DefaultKeyPaths() {
		signer, err := ReadSigner(path)
		if err != nil {
			continue
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}

	methods = append(methods,
		ssh.PasswordCallback(passwordProvider),
		ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			password, err := passwordProvider()
			if err != nil {
				return nil, err
			}
			answers := make([]string, len(questions))
			for i := range questions {
				answers[i] = password
			}
			return answers, nil
		}),
	)

	cleanup := func() {
		for _, fn := range cleanups {
			fn()
		}
	}
	return methods, cleanup, nil
}

func NewPasswordProvider(inv Invocation) func() (string, error) {
	var mu sync.Mutex
	var cached string
	var cachedErr error
	var resolved bool

	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if resolved {
			return cached, cachedErr
		}
		resolved = true
		cached, cachedErr = ResolvePassword(inv)
		return cached, cachedErr
	}
}

func ResolvePassword(inv Invocation) (string, error) {
	if password := os.Getenv("KUBEVM_SSH_PASSWORD"); password != "" {
		return password, nil
	}
	return PromptPassword(inv)
}

func PromptPassword(inv Invocation) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("no SSH authentication methods available; set SSH_AUTH_SOCK, add a key under ~/.ssh, set KUBEVM_SSH_PASSWORD, or run from a terminal to enter a password")
	}
	defer tty.Close()

	if _, err := fmt.Fprintf(tty, "%s@%s password: ", inv.User, inv.Host); err != nil {
		return "", fmt.Errorf("prompt SSH password: %w", err)
	}
	password, err := term.ReadPassword(int(tty.Fd()))
	if _, printErr := fmt.Fprintln(tty); printErr != nil && err == nil {
		err = printErr
	}
	if err != nil {
		return "", fmt.Errorf("read SSH password: %w", err)
	}
	return string(password), nil
}

func IdentityKeySources(inv Invocation) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 4)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if _, ok := seen[value]; ok {
			return
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	add(inv.IdentityFile)
	add(inv.PrivateKey)
	add(os.Getenv("KUBEVM_SSH_KEY"))
	add(os.Getenv("KUBEVM_SSH_PRIVATE_KEY"))
	return out
}

func ParseKeySpec(spec string) (ssh.Signer, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("empty SSH key")
	}
	if info, err := os.Stat(spec); err == nil && !info.IsDir() {
		return ReadSigner(spec)
	}
	return ssh.ParsePrivateKey([]byte(spec))
}

func GenerateKeyPair() (string, string, error) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", fmt.Errorf("generate SSH private key: %w", err)
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})
	publicKey, err := ssh.NewPublicKey(&privateKey.PublicKey)
	if err != nil {
		return "", "", fmt.Errorf("generate SSH public key: %w", err)
	}
	return string(privatePEM), string(ssh.MarshalAuthorizedKey(publicKey)), nil
}

func DefaultKeyPaths() []string {
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return nil
	}
	sshDir := filepath.Join(homeDir, ".ssh")
	return []string{
		filepath.Join(sshDir, "id_ed25519"),
		filepath.Join(sshDir, "id_ecdsa"),
		filepath.Join(sshDir, "id_rsa"),
	}
}

func ReadSigner(path string) (ssh.Signer, error) {
	keyData, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(keyData)
}

func DefaultHostKeyCallback(inv Invocation) (ssh.HostKeyCallback, error) {
	if inv.IgnoreHostKey || ShouldIgnoreHostKey() {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	knownHostsPath := filepath.Join(homeDir, ".ssh", "known_hosts")
	callback, err := knownhosts.New(knownHostsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("load known_hosts: %w", err)
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if callback != nil {
			err := callback(hostname, remote, key)
			if err == nil {
				return nil
			}
			var keyErr *knownhosts.KeyError
			if !errors.As(err, &keyErr) || len(keyErr.Want) > 0 {
				return err
			}
		}

		accepted, err := ApproveUnknownHost(hostname, key)
		if err != nil {
			return err
		}
		if !accepted {
			return fmt.Errorf("knownhosts: key is unknown")
		}
		if err := AppendKnownHost(knownHostsPath, hostname, key); err != nil {
			return err
		}
		return nil
	}, nil
}

func ShouldIgnoreHostKey() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUBEVM_SSH_IGNORE_HOST_KEY"))) {
	case "1", "true", "yes", "y":
		return true
	default:
		return false
	}
}

func ApproveUnknownHost(hostname string, key ssh.PublicKey) (bool, error) {
	if ShouldAutoAcceptUnknownHosts() {
		return true, nil
	}
	return PromptHostKey(hostname, key)
}

func ShouldAutoAcceptUnknownHosts() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUBEVM_SSH_ACCEPT_NEW_HOSTS"))) {
	case "1", "true", "yes", "y":
		return true
	default:
		return false
	}
}

func PromptHostKey(hostname string, key ssh.PublicKey) (bool, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false, fmt.Errorf("ssh host %s is unknown; set KUBEVM_SSH_ACCEPT_NEW_HOSTS=1 or run from a terminal to confirm the host key", DisplayHost(hostname))
	}
	defer tty.Close()

	if _, err := fmt.Fprintf(tty, "The authenticity of host '%s' can't be established.\nKey fingerprint is %s.\nTrust this host and add it to known_hosts? (yes/no): ", DisplayHost(hostname), ssh.FingerprintSHA256(key)); err != nil {
		return false, fmt.Errorf("prompt SSH host key: %w", err)
	}
	answer, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("read SSH host key confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "yes", "y":
		return true, nil
	default:
		return false, nil
	}
}

func AppendKnownHost(path, hostname string, key ssh.PublicKey) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create known_hosts directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open known_hosts: %w", err)
	}
	defer file.Close()

	line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key)
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	if _, err := io.WriteString(file, line); err != nil {
		return fmt.Errorf("write known_hosts entry: %w", err)
	}
	return nil
}

func DisplayHost(hostname string) string {
	host, port, err := net.SplitHostPort(hostname)
	if err != nil {
		return hostname
	}
	if port == "22" {
		return host
	}
	return hostname
}
