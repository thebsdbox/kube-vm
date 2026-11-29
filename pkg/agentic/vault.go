package agentic

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	minSecretBytes = 8
	maxSecretBytes = 16 << 10
	maxSecrets     = 128
	vaultKeyFile   = "vault.key"
	vaultFile      = "vault.json"
)

var (
	secretNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	envNamePattern    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	// Variables that would let a stored "secret" change how guest shells,
	// loaders or tools execute instead of merely supplying a credential.
	reservedEnv = map[string]bool{
		"BASHOPTS": true, "BASH_ENV": true, "CDPATH": true, "CI": true, "ENV": true, "GLOBIGNORE": true,
		"HOME": true, "IFS": true, "LOGNAME": true, "NODE_OPTIONS": true, "NODE_PATH": true, "NO_COLOR": true,
		"OLDPWD": true, "PATH": true, "PERL5LIB": true, "PERL5OPT": true, "PROMPT_COMMAND": true, "PS1": true,
		"PS2": true, "PS4": true, "PWD": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "RUBYOPT": true,
		"SHELL": true, "SHELLOPTS": true, "TERM": true, "TMPDIR": true, "USER": true, "IS_SANDBOX": true,
	}
	reservedEnvPrefixes = []string{"BASH_FUNC_", "GIT_", "KUBE_VM_", "LD_", "SUDO_", "SYSTEMD_"}
)

// Secret is the metadata of a vault entry. Values are never returned.
type Secret struct {
	Name        string    `json:"name"`
	Env         string    `json:"env"`
	Description string    `json:"description,omitempty"`
	Fingerprint string    `json:"fingerprint"`
	Length      int       `json:"length"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type sealedSecret struct {
	Secret
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

type vaultDocument struct {
	Version int             `json:"version"`
	Secrets []*sealedSecret `json:"secrets"`
}

// Vault stores API keys encrypted at rest with AES-256-GCM. The data key is
// derived from a random 32-byte master key kept beside the vault with 0600
// permissions; each ciphertext is bound to its secret name.
type Vault struct {
	mu      sync.Mutex
	dir     string
	aead    cipher.AEAD
	macKey  []byte
	secrets map[string]*sealedSecret
}

// ValidateSecretName reports whether name is a valid vault key name.
func ValidateSecretName(name string) error {
	if !secretNamePattern.MatchString(name) {
		return errors.New("secret name must be 1-64 letters, digits, '.', '_' or '-' and start with a letter or digit")
	}
	return nil
}

// ValidateEnvName reports whether env may be injected into agent processes.
func ValidateEnvName(env string) error {
	if !envNamePattern.MatchString(env) {
		return errors.New("environment variable must match [A-Z_][A-Z0-9_]*")
	}
	if reservedEnv[env] {
		return fmt.Errorf("environment variable %s is reserved", env)
	}
	for _, prefix := range reservedEnvPrefixes {
		if strings.HasPrefix(env, prefix) {
			return fmt.Errorf("environment variables starting with %s are reserved", prefix)
		}
	}
	return nil
}

func validateSecretValue(value []byte) error {
	if len(value) < minSecretBytes || len(value) > maxSecretBytes {
		return fmt.Errorf("secret value must be %d bytes to %d KiB", minSecretBytes, maxSecretBytes>>10)
	}
	if !utf8.Valid(value) {
		return errors.New("secret value must be valid UTF-8")
	}
	for _, r := range string(value) {
		if r < 0x20 || r == 0x7f {
			return errors.New("secret value must be a single line without control characters")
		}
	}
	return nil
}

// OpenVault loads or initializes the vault in dir.
func OpenVault(dir string) (*Vault, error) {
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	master, err := loadOrCreateKey(filepath.Join(dir, vaultKeyFile))
	if err != nil {
		return nil, err
	}
	encKey := derive(master, "kube-vm agentic vault encryption v1")
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	v := &Vault{dir: dir, aead: aead, macKey: derive(master, "kube-vm agentic vault fingerprint v1"), secrets: map[string]*sealedSecret{}}
	raw, err := readPrivateFile(filepath.Join(dir, vaultFile), 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	var doc vaultDocument
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 1 {
		return nil, errors.New("agentic vault is corrupt or from an unsupported version")
	}
	for _, s := range doc.Secrets {
		if s == nil || ValidateSecretName(s.Name) != nil {
			return nil, errors.New("agentic vault contains an invalid entry")
		}
		if _, err := v.open(s); err != nil {
			return nil, fmt.Errorf("agentic vault entry %s cannot be decrypted with %s: %w", s.Name, vaultKeyFile, err)
		}
		v.secrets[s.Name] = s
	}
	return v, nil
}

func derive(master []byte, label string) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte(label))
	return mac.Sum(nil)
}

func loadOrCreateKey(path string) ([]byte, error) {
	key, err := readPrivateFile(path, 64)
	if err == nil {
		if len(key) != 32 {
			return nil, errors.New("agentic vault key must be exactly 32 bytes")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(key)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(path)
		return nil, err
	}
	return key, nil
}

func (v *Vault) aad(name string) []byte { return []byte("kube-vm-agentic-secret:v1:" + name) }

func (v *Vault) open(s *sealedSecret) ([]byte, error) {
	if len(s.Nonce) != v.aead.NonceSize() {
		return nil, errors.New("invalid nonce")
	}
	return v.aead.Open(nil, s.Nonce, s.Ciphertext, v.aad(s.Name))
}

func (v *Vault) fingerprint(value []byte) string {
	mac := hmac.New(sha256.New, v.macKey)
	mac.Write(value)
	return "hmac:" + hex.EncodeToString(mac.Sum(nil))[:8]
}

// List returns metadata for all secrets sorted by name.
func (v *Vault) List() []Secret {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]Secret, 0, len(v.secrets))
	for _, s := range v.secrets {
		out = append(out, s.Secret)
	}
	slices.SortFunc(out, func(a, b Secret) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Get returns the metadata of one secret.
func (v *Vault) Get(name string) (Secret, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s, ok := v.secrets[name]
	if !ok {
		return Secret{}, false
	}
	return s.Secret, true
}

// Put creates or rotates a secret and reports whether it replaced one.
func (v *Vault) Put(name, env, description string, value []byte) (Secret, bool, error) {
	if err := ValidateSecretName(name); err != nil {
		return Secret{}, false, err
	}
	if err := ValidateEnvName(env); err != nil {
		return Secret{}, false, err
	}
	if len(description) > 200 || strings.ContainsFunc(description, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return Secret{}, false, errors.New("description must be at most 200 printable characters")
	}
	if err := validateSecretValue(value); err != nil {
		return Secret{}, false, err
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return Secret{}, false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	previous, rotated := v.secrets[name]
	if !rotated && len(v.secrets) >= maxSecrets {
		return Secret{}, false, fmt.Errorf("vault holds at most %d secrets", maxSecrets)
	}
	now := time.Now().UTC()
	entry := &sealedSecret{
		Secret: Secret{Name: name, Env: env, Description: description, Fingerprint: v.fingerprint(value),
			Length: len(value), CreatedAt: now, UpdatedAt: now},
		Nonce: nonce, Ciphertext: v.aead.Seal(nil, nonce, value, v.aad(name)),
	}
	if rotated {
		entry.CreatedAt = previous.CreatedAt
	}
	v.secrets[name] = entry
	if err := v.saveLocked(); err != nil {
		if rotated {
			v.secrets[name] = previous
		} else {
			delete(v.secrets, name)
		}
		return Secret{}, false, err
	}
	return entry.Secret, rotated, nil
}

// Delete removes a secret.
func (v *Vault) Delete(name string) (Secret, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s, ok := v.secrets[name]
	if !ok {
		return Secret{}, fmt.Errorf("secret %q not found", name)
	}
	delete(v.secrets, name)
	if err := v.saveLocked(); err != nil {
		v.secrets[name] = s
		return Secret{}, err
	}
	return s.Secret, nil
}

// reveal decrypts a secret value for injection. Callers must not log it.
func (v *Vault) reveal(name string) ([]byte, Secret, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s, ok := v.secrets[name]
	if !ok {
		return nil, Secret{}, fmt.Errorf("secret %q not found", name)
	}
	value, err := v.open(s)
	if err != nil {
		return nil, Secret{}, fmt.Errorf("secret %q cannot be decrypted", name)
	}
	return value, s.Secret, nil
}

func (v *Vault) saveLocked() error {
	doc := vaultDocument{Version: 1}
	for _, s := range v.secrets {
		doc.Secrets = append(doc.Secrets, s)
	}
	slices.SortFunc(doc.Secrets, func(a, b *sealedSecret) int { return strings.Compare(a.Name, b.Name) })
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(v.dir, vaultFile), raw)
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("%s must not be accessible by group or others: %w", dir, err)
		}
	}
	return nil
}

func readPrivateFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must not be accessible by group or others (chmod 600)", path)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is too large", path)
	}
	return os.ReadFile(path)
}

func writePrivateFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
