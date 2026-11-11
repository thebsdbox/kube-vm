package config

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kube-vm-builder/pkg/protocol"

	"golang.org/x/sys/unix"
)

type BootstrapOptions struct {
	ConfigPath, DataDir, RuntimeDir string
	MemoryKeyDir                    string
	Reset, Force                    bool
}

// privateDirectory walks with O_NOFOLLOW and pins the resulting directory.
// Existing ancestors may be shared with root, but must never be writable by others.
func privateDirectory(path string) (*os.Root, error) {
	return layoutDirectory(path, true)
}

func layoutDirectory(path string, create bool) (*os.Root, error) {
	return managedDirectory(path, create, true)
}

// OpenImageDirectory accepts existing safe 0755 base-disk directories as well
// as private ones. Newly created directories are always 0700.
func OpenImageDirectory(path string) (*os.Root, error) {
	return managedDirectory(path, true, false)
}

func managedDirectory(path string, create, private bool) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errors.New("layout paths must be clean absolute directory paths")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { unix.Close(fd) }()
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		directory := "/" + filepath.Join(parts[:i+1]...)
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(e, unix.ENOENT) {
			if !create {
				return nil, nil
			}
			if e = unix.Mkdirat(fd, part, 0700); e != nil {
				return nil, fmt.Errorf("cannot create private directory %q: %w", directory, e)
			}
			if e = unix.Fsync(fd); e != nil {
				return nil, fmt.Errorf("cannot sync parent of layout directory %q: %w", directory, e)
			}
			next, e = unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		if e != nil {
			return nil, fmt.Errorf("cannot securely open layout directory %q: %w", directory, e)
		}
		unix.Close(fd)
		fd = next
		var st unix.Stat_t
		if e := unix.Fstat(fd, &st); e != nil {
			return nil, fmt.Errorf("cannot inspect layout directory %q: %w", directory, e)
		}
		if !trustedOwner(st.Uid) || st.Mode&0022 != 0 {
			return nil, fmt.Errorf("layout directory %q has owner UID %d and mode %04o; must be owned by root or current UID %d and not group/world writable", directory, st.Uid, st.Mode&07777, os.Geteuid())
		}
		if private && i == len(parts)-1 && (st.Mode&07777 != 0700 || st.Uid != uint32(os.Geteuid())) {
			return nil, fmt.Errorf("private layout directory %q has owner UID %d and mode %04o; must be owned by current UID %d and mode 0700", directory, st.Uid, st.Mode&07777, os.Geteuid())
		}
	}
	return os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", fd))
}

func randomHex() (string, error) {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}

func readProtected(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("cannot securely open protected file")
	}
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || !safeFile(st) || st.Nlink != 1 {
		return nil, errors.New("protected file must be a singly linked operator/root-owned regular 0600 file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("cannot read bounded protected file")
	}
	return data, nil
}

func certificate() ([]byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "kube-vm localhost"},
		NotBefore: time.Now().Add(-5 * time.Minute), NotAfter: time.Now().AddDate(1, 0, 0),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

// Bootstrap creates a managed layout. Reset only replaces config, API tokens
// and TLS credentials; signing identity and all data are retained.
func Bootstrap(o BootstrapOptions) (err error) {
	if Elevated() {
		return errors.New("configuration initialization refuses setuid/setgid execution")
	}
	if o.Reset && !o.Force {
		return errors.New("reset requires --force (stop services first)")
	}
	if o.ConfigPath == "" {
		o.ConfigPath = DefaultPath
	}
	if !filepath.IsAbs(o.ConfigPath) || filepath.Clean(o.ConfigPath) != o.ConfigPath {
		return errors.New("configuration path must be clean and absolute")
	}
	var old Config
	if o.Reset {
		old, err = Load(o.ConfigPath, true, false)
		if err != nil && o.MemoryKeyDir == "" {
			return errors.New("reset cannot determine the existing memory encryption policy; recovery requires explicit --memory-key-dir PATH")
		}
		if old.KubeVM.MemoryKeyDir != nil && o.MemoryKeyDir != "" && o.MemoryKeyDir != *old.KubeVM.MemoryKeyDir {
			return errors.New("reset cannot change the configured memory key directory; keys are never moved")
		}
		if err != nil || old.Layout == nil {
			if o.DataDir == "" || o.RuntimeDir == "" {
				return errors.New("reset requires a managed configuration, or explicit --data-dir and --runtime-dir for recovery")
			}
			// Recovery never discovers paths from malformed JSON. Require an
			// independently protected source plus the fixed signing identity.
			r, e := layoutDirectory(filepath.Dir(o.ConfigPath), false)
			if e != nil {
				return e
			}
			if r == nil {
				return errors.New("reset requires an existing protected configuration")
			}
			_, e = readProtected(r, filepath.Base(o.ConfigPath), MaxBytes)
			r.Close()
			if e != nil {
				return e
			}
			canonicalKey := filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.key")
			if err != nil {
				old.Builder.SigningKey = &canonicalKey
			}
			old.Layout = &Layout{DataDir: o.DataDir, RuntimeDir: o.RuntimeDir}
			err = nil
		}
		if o.DataDir != "" && o.DataDir != old.Layout.DataDir || o.RuntimeDir != "" && o.RuntimeDir != old.Layout.RuntimeDir {
			return errors.New("reset cannot relocate existing storage or runtime paths")
		}
		o.DataDir, o.RuntimeDir = old.Layout.DataDir, old.Layout.RuntimeDir
	}
	if o.DataDir == "" {
		o.DataDir = "/var/lib/kube-vm"
	}
	if o.RuntimeDir == "" {
		o.RuntimeDir = filepath.Dir(protocol.DefaultControlSocket)
	}
	builderRuntime := o.RuntimeDir + "-builder"
	imageDir := filepath.Join(o.DataDir, "base-disks")
	imageRoot, err := managedDirectory(imageDir, false, false)
	if err != nil {
		return err
	}
	if imageRoot != nil {
		imageRoot.Close()
	}
	directories := []string{filepath.Dir(o.ConfigPath), filepath.Join(filepath.Dir(o.ConfigPath), "keys"), o.DataDir, filepath.Join(o.DataDir, "vms"), filepath.Join(o.DataDir, "snapshots"), filepath.Join(o.DataDir, "builder"), o.RuntimeDir, builderRuntime}
	for _, dir := range directories {
		r, e := layoutDirectory(dir, false)
		if e != nil {
			return e
		}
		if r != nil {
			r.Close()
		}
	}
	root, err := privateDirectory(filepath.Dir(o.ConfigPath))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(o.ConfigPath)
	if !o.Reset {
		if _, e := root.Lstat(name); !errors.Is(e, os.ErrNotExist) {
			return errors.New("configuration already exists or cannot be inspected")
		}
	}
	privatePath := filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.key")
	if o.Reset && (old.Builder.SigningKey == nil || *old.Builder.SigningKey != privatePath) {
		return errors.New("reset refuses a changed signing key path")
	}
	keys, err := layoutDirectory(filepath.Join(filepath.Dir(o.ConfigPath), "keys"), !o.Reset)
	if err != nil {
		return err
	}
	if keys == nil {
		return errors.New("reset requires an existing signing identity")
	}
	defer keys.Close()
	var createdKeys []string
	var created []string
	published := false
	defer func() {
		if err != nil && !published {
			for _, p := range created {
				_ = root.Remove(p)
			}
			for _, p := range createdKeys {
				_ = keys.Remove(p)
			}
		}
	}()
	write := func(r *os.Root, path string, data []byte, mode os.FileMode) error {
		f, e := r.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if e != nil {
			return errors.New("refusing to overwrite an existing credential or configuration file")
		}
		_, e = f.Write(data)
		e = errors.Join(e, f.Sync(), f.Close())
		if e != nil {
			_ = r.Remove(path)
		}
		return e
	}
	if o.Reset {
		readKey := func(name string, size int) ([]byte, error) {
			b, e := readProtected(keys, name, int64(size*2+2))
			if e != nil {
				return nil, errors.New("cannot read signing identity")
			}
			b, e = hex.DecodeString(strings.TrimSpace(string(b)))
			if e != nil || len(b) != size {
				return nil, errors.New("invalid signing identity")
			}
			return b, nil
		}
		priv, e := readKey("image.key", ed25519.PrivateKeySize)
		if e != nil {
			return e
		}
		pub, e := readKey("image.pub", ed25519.PublicKeySize)
		if e != nil {
			return e
		}
		if !bytes.Equal(ed25519.NewKeyFromSeed(priv[:32]), priv) || !bytes.Equal(priv[32:], pub) {
			return errors.New("inconsistent signing identity")
		}
	} else {
		for _, p := range []string{"image.key", "image.pub"} {
			if _, e := keys.Lstat(p); !errors.Is(e, os.ErrNotExist) {
				return errors.New("signing identity already exists or cannot be inspected")
			}
		}
		pub, priv, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			return e
		}
		for _, k := range []struct {
			name string
			data []byte
		}{{"image.key", priv}, {"image.pub", pub}} {
			if e = write(keys, k.name, []byte(hex.EncodeToString(k.data)+"\n"), 0600); e != nil {
				return e
			}
			createdKeys = append(createdKeys, k.name)
		}
	}
	for _, dir := range directories {
		r, e := privateDirectory(dir)
		if e != nil {
			return e
		}
		r.Close()
	}
	imageRoot, err = OpenImageDirectory(imageDir)
	if err != nil {
		return err
	}
	imageRoot.Close()
	id, err := randomHex()
	if err != nil {
		return err
	}
	cert, key, err := certificate()
	if err != nil {
		return err
	}
	certName, keyName := "tls-"+id+".crt", "tls-"+id+".key"
	for _, f := range []struct {
		name string
		data []byte
	}{{certName, cert}, {keyName, key}} {
		if err = write(root, f.name, f.data, 0600); err != nil {
			return err
		}
		created = append(created, f.name)
	}
	vmToken, err := randomHex()
	if err != nil {
		return err
	}
	builderToken, err := randomHex()
	if err != nil {
		return err
	}
	ptr := func(s string) *string { return &s }
	enabled, port := true, 9090
	certPath, keyPath := filepath.Join(filepath.Dir(o.ConfigPath), certName), filepath.Join(filepath.Dir(o.ConfigPath), keyName)
	cfg := Config{
		Layout:  &Layout{DataDir: o.DataDir, RuntimeDir: o.RuntimeDir},
		KubeVM:  VM{Server: &enabled, Socket: ptr(filepath.Join(o.RuntimeDir, filepath.Base(protocol.DefaultControlSocket))), WebHost: ptr("127.0.0.1"), WebPort: &port, WebToken: &vmToken, TLSCert: &certPath, TLSKey: &keyPath, VMDir: ptr(filepath.Join(o.DataDir, "vms")), SnapshotDir: ptr(filepath.Join(o.DataDir, "snapshots")), ImageDir: &imageDir},
		Builder: Builder{Enabled: &enabled, Socket: ptr(filepath.Join(builderRuntime, filepath.Base(protocol.DefaultBuilderSocket))), HTTP: ptr("127.0.0.1:9091"), Token: &builderToken, WorkDir: ptr(filepath.Join(o.DataDir, "builder")), SigningKey: &privatePath, MaxSize: ptr("64G"), TLSCert: &certPath, TLSKey: &keyPath},
	}
	// Reset must not silently disable an existing memory encryption policy or
	// replace its keys. Bootstrap never deletes the operator-owned key directory.
	if o.Reset {
		cfg.KubeVM.MemoryKeyDir = old.KubeVM.MemoryKeyDir
	}
	if o.MemoryKeyDir != "" {
		cfg.KubeVM.MemoryKeyDir = &o.MemoryKeyDir
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	stage := ".config-" + id
	if err = write(root, stage, append(data, '\n'), 0600); err != nil {
		return err
	}
	created = append(created, stage)
	syncDirectory := func(r *os.Root) error {
		d, e := r.Open(".")
		if e != nil {
			return e
		}
		defer d.Close()
		return d.Sync()
	}
	if syncDirectory(keys) != nil || syncDirectory(root) != nil {
		return errors.New("cannot sync staged credentials")
	}
	if o.Reset {
		backup, e := readProtected(root, name, MaxBytes)
		if e != nil {
			return e
		}
		backupName := name + ".backup-" + id
		if err = write(root, backupName, backup, 0600); err != nil {
			return err
		}
		created = append(created, backupName)
		if syncDirectory(root) != nil {
			return errors.New("cannot sync configuration backup")
		}
		err = root.Rename(stage, name)
	} else {
		err = root.Link(stage, name)
		if err == nil {
			_ = root.Remove(stage)
		}
	}
	if err != nil {
		return errors.New("cannot publish configuration")
	}
	published = true
	if err = syncDirectory(root); err != nil {
		return errors.New("cannot sync configuration directory")
	}
	return nil
}
