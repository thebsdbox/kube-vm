// Package memorycrypt encrypts persisted VM memory using server-held AES keys.
// It deliberately has no key deletion or remote export operation: old keys must
// remain available for checkpoints and paused VMs created before rotation.
package memorycrypt

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// Default is the daemon-wide persistence policy, shared by every VM, including
// automatic idle pauses. Without Configure, legacy non-sensitive saves remain
// plaintext and sensitive-file persistence remains forbidden by the VMM.
var Default = &Manager{}

type KeyInfo struct {
	ID string `json:"id"`
}

type Status struct {
	Configured bool      `json:"configured"`
	Enabled    bool      `json:"enabled"`
	Active     string    `json:"active"`
	Keys       []KeyInfo `json:"keys"`
}

type Manager struct {
	mu     sync.RWMutex
	dir    string
	root   *os.Root
	active string
}

// Configure enables a fail-closed default encryption policy. Until a key is
// generated or imported, default writes fail rather than falling back to plaintext.
// Explicit operation-scoped plaintext is separate from this default. The key
// directory must be owned by the daemon user and kept on trusted storage.
func (m *Manager) Configure(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dir != "" {
		return errors.New("memory key manager is already configured")
	}
	if dir == "" {
		return errors.New("memory key directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	root, err := openKeyDirectory(abs)
	if err != nil {
		return err
	}
	defer func() {
		if m.root != root {
			_ = root.Close()
		}
	}()
	active := ""
	b, err := privateRead(root, "active", 33)
	if err == nil {
		active = strings.TrimSpace(string(b))
		clear(b)
		if !validID(active) {
			return errors.New("invalid active memory key ID")
		}
		key, err := loadKey(root, active)
		if err != nil {
			return fmt.Errorf("load active memory key: %w", err)
		}
		clear(key)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	m.dir, m.root, m.active = abs, root, active
	return nil
}

// openKeyDirectory never resolves a directory component through a symlink.
// Pin each component before inspecting or using it. Root/current-user-owned
// ancestors must not be group/world writable, except trusted sticky directories
// such as /tmp, where other users cannot replace our owned directory entries.
func openKeyDirectory(path string) (*os.Root, error) {
	if path == "/" {
		return nil, errors.New("memory key directory cannot be the filesystem root")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(fd) }()
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i := 0; ; i++ {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return nil, err
		}
		trusted := st.Uid == 0 || st.Uid == uint32(os.Geteuid())
		if !trusted || (st.Mode&0022 != 0 && st.Mode&unix.S_ISVTX == 0) {
			return nil, errors.New("memory key directory ancestors must be root/current-user owned and not group/world writable unless sticky")
		}
		if i == len(parts) {
			if st.Uid != uint32(os.Geteuid()) || st.Mode&07777 != 0700 {
				return nil, errors.New("memory key directory must be current-user owned with mode exactly 0700")
			}
			// OpenRoot duplicates the pinned descriptor, not the original path.
			return os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", fd))
		}
		next, err := unix.Openat(fd, parts[i], unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			if err := unix.Mkdirat(fd, parts[i], 0700); err != nil && !errors.Is(err, unix.EEXIST) {
				return nil, err
			}
			if err := unix.Fsync(fd); err != nil {
				return nil, err
			}
			next, err = unix.Openat(fd, parts[i], unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		if err != nil {
			return nil, fmt.Errorf("securely open memory key directory component: %w", err)
		}
		_ = unix.Close(fd)
		fd = next
	}
}

// Close releases the directory descriptor without disabling encryption policy.
// Subsequent key operations fail closed; this manager cannot be reconfigured.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.root == nil {
		return nil
	}
	return m.root.Close()
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && id == strings.ToLower(id)
}

func keyID(key []byte) string {
	h := sha256.Sum256(key)
	return hex.EncodeToString(h[:16])
}

func privateRead(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return nil, errors.New("memory key files must be singly linked, current-user-owned regular files with mode exactly 0600")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		clear(b)
		return nil, err
	}
	if int64(len(b)) > limit {
		clear(b)
		return nil, errors.New("memory key file is too large")
	}
	return b, nil
}

func loadKey(root *os.Root, id string) ([]byte, error) {
	if !validID(id) {
		return nil, errors.New("invalid memory key ID")
	}
	b, err := privateRead(root, id+".key", 32)
	if err != nil {
		return nil, fmt.Errorf("memory key %s unavailable: %w", id, err)
	}
	if len(b) != 32 || keyID(b) != id {
		clear(b)
		return nil, errors.New("memory key length or fingerprint mismatch")
	}
	return b, nil
}

func syncDir(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (m *Manager) activate(id string) error {
	b, err := loadKey(m.root, id)
	if err != nil {
		return err
	}
	clear(b)
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	name := ".active-" + hex.EncodeToString(random[:])
	f, err := m.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = m.root.Remove(name) }()
	if _, err := io.WriteString(f, id+"\n"); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := m.root.Rename(name, "active"); err != nil {
		return err
	}
	// The rename already changed the policy, even if directory sync fails.
	m.active = id
	return syncDir(m.root)
}

func (m *Manager) status() (Status, error) {
	s := Status{Configured: m.dir != "", Enabled: m.active != "", Active: m.active, Keys: []KeyInfo{}}
	if m.dir == "" {
		return s, nil
	}
	f, err := m.root.Open(".")
	if err != nil {
		return s, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return s, err
	}
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".key")
		if strings.HasSuffix(entry.Name(), ".key") && validID(id) {
			s.Keys = append(s.Keys, KeyInfo{ID: id})
		}
	}
	sort.Slice(s.Keys, func(i, j int) bool { return s.Keys[i].ID < s.Keys[j].ID })
	return s, nil
}

// Manage never returns key material. Imported keys are exactly 32 random bytes,
// encoded as base64 for transport; no password-based keys are accepted.
func (m *Manager) Manage(action string, payload map[string]any) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if action == "status" {
		return m.status()
	}
	if m.dir == "" {
		return Status{}, errors.New("configure --memory-key-dir on the daemon first")
	}
	switch action {
	case "generate", "import":
		var key []byte
		if action == "generate" {
			key = make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				clear(key)
				return Status{}, err
			}
		} else {
			encoded, _ := payload["key"].(string)
			if len(encoded) != 44 {
				return Status{}, errors.New("import requires a base64-encoded 32-byte key")
			}
			var err error
			key, err = base64.StdEncoding.Strict().DecodeString(encoded)
			if err != nil || len(key) != 32 {
				clear(key)
				return Status{}, errors.New("import requires a base64-encoded 32-byte key")
			}
		}
		defer clear(key)
		id := keyID(key)
		name := id + ".key"
		f, err := m.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0600)
		if err != nil {
			return Status{}, fmt.Errorf("create memory key (duplicates are not overwritten): %w", err)
		}
		_, writeErr := f.Write(key)
		if writeErr == nil {
			writeErr = f.Sync()
		}
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			_ = m.root.Remove(name)
			return Status{}, errors.Join(writeErr, closeErr)
		}
		if err := syncDir(m.root); err != nil {
			return Status{}, err
		}
		if m.active == "" {
			if err := m.activate(id); err != nil {
				return Status{}, err
			}
		}
	case "activate":
		id, _ := payload["id"].(string)
		if err := m.activate(id); err != nil {
			return Status{}, err
		}
	default:
		return Status{}, errors.New("unknown memory key operation")
	}
	return m.status()
}

func (m *Manager) Enabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dir != "" && m.active != ""
}

// Configured reports whether default persistence requires encryption, even
// when no usable active key exists yet.
func (m *Manager) Configured() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dir != ""
}
