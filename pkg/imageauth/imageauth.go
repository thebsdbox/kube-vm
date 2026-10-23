// Package imageauth authenticates complete logical disk images and pins their
// verified bytes in Linux sealed anonymous files, independent of host paths.
package imageauth

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const ManifestSuffix = ".manifest"
const SignatureSuffix = ".sig"
const manifestSize = 60

var magic = [16]byte{'k', 'u', 'b', 'e', 'v', 'm', '-', 'i', 'm', 'a', 'g', 'e'}

// Policy is operator configuration, never a field of VM/provision requests.
type Policy struct {
	Required       bool
	TrustedKeys    []ed25519.PublicKey
	MaxBytes       int64
	AllowSnapshots bool
}

func PolicyFromEnv() (Policy, error) {
	return policyFromEnv(nil)
}

// VerificationPolicyFromEnv adds explicit keys only for offline verification.
// VM and provisioning boundaries always use PolicyFromEnv without request keys.
func VerificationPolicyFromEnv(publicKeyPaths []string) (Policy, error) {
	p, err := policyFromEnv(publicKeyPaths)
	p.Required = true
	return p, err
}

func policyFromEnv(publicKeyPaths []string) (Policy, error) {
	return policyForIdentity(elevatedIdentity(), publicKeyPaths, loadPrivilegedPolicy)
}

func elevatedIdentity() bool {
	return os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid()
}

func policyForIdentity(elevated bool, publicKeyPaths []string, privileged func() (Policy, error)) (Policy, error) {
	if elevated {
		if len(publicKeyPaths) != 0 {
			return Policy{}, fmt.Errorf("explicit trusted keys are unavailable in setuid/setgid mode")
		}
		return privileged()
	}
	p := Policy{MaxBytes: 64 << 30}
	for name, target := range map[string]*bool{
		"KUBEVM_REQUIRE_IMAGE_SIGNATURES": &p.Required,
		"KUBEVM_ALLOW_UNSIGNED_SNAPSHOTS": &p.AllowSnapshots,
	} {
		if s := os.Getenv(name); s != "" {
			v, err := strconv.ParseBool(s)
			if err != nil {
				return p, fmt.Errorf("%s: %w", name, err)
			}
			*target = v
		}
	}
	if s := os.Getenv("KUBEVM_IMAGE_MAX_BYTES"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 || n == int64(^uint64(0)>>1) {
			return p, fmt.Errorf("invalid KUBEVM_IMAGE_MAX_BYTES")
		}
		p.MaxBytes = n
	}
	if s := os.Getenv("KUBEVM_TRUSTED_IMAGE_KEYS"); s != "" {
		paths := strings.Split(s, ",")
		if len(paths) > 32 {
			return p, fmt.Errorf("at most 32 trusted image keys")
		}
		for _, path := range paths {
			b, err := readKey(strings.TrimSpace(path), ed25519.PublicKeySize)
			if err != nil {
				return p, err
			}
			p.TrustedKeys = append(p.TrustedKeys, ed25519.PublicKey(b))
		}
	}
	if len(p.TrustedKeys)+len(publicKeyPaths) > 32 {
		return p, fmt.Errorf("at most 32 trusted image keys")
	}
	for _, path := range publicKeyPaths {
		key, err := ReadPublicKey(path)
		if err != nil {
			return p, err
		}
		p.TrustedKeys = append(p.TrustedKeys, key)
	}
	if p.Required && len(p.TrustedKeys) == 0 {
		return p, fmt.Errorf("signature policy requires independently provisioned trusted image keys")
	}
	return p, nil
}

func readKey(path string, size int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(size*2+3)))
	if err != nil {
		return nil, err
	}
	if len(b) > size*2+2 {
		return nil, fmt.Errorf("key file exceeds limit")
	}
	b, err = hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(b) != size {
		return nil, fmt.Errorf("invalid Ed25519 key %q (want %d hex bytes)", path, size)
	}
	return b, nil
}

func ReadPublicKey(path string) (ed25519.PublicKey, error) {
	b, err := readKey(path, ed25519.PublicKeySize)
	return ed25519.PublicKey(b), err
}

func Keygen(privatePath, publicPath string) error {
	if elevatedIdentity() {
		return fmt.Errorf("key generation is unavailable in setuid/setgid mode; run with matching real/effective identities")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	defer clear(priv)
	if err := writeExclusive(privatePath, []byte(hex.EncodeToString(priv)+"\n"), 0600); err != nil {
		return err
	}
	if err := writeExclusive(publicPath, []byte(hex.EncodeToString(pub)+"\n"), 0644); err != nil {
		_ = os.Remove(privatePath)
		return err
	}
	return nil
}

func writeExclusive(path string, b []byte, mode os.FileMode) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, f.Close())
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return err
}

func Sign(path, keyPath string) error {
	if elevatedIdentity() {
		return fmt.Errorf("image signing is unavailable in setuid/setgid mode; run with matching real/effective identities")
	}
	key, err := readKey(keyPath, ed25519.PrivateKeySize)
	if err != nil {
		return err
	}
	defer clear(key)
	private := ed25519.PrivateKey(key)
	if !bytes.Equal(ed25519.NewKeyFromSeed(private.Seed()), private) {
		return fmt.Errorf("inconsistent Ed25519 private key")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 {
		return fmt.Errorf("image must be a nonempty regular file")
	}
	digest, err := Hash(f, st.Size())
	if err != nil {
		return err
	}
	after, err := f.Stat()
	if err != nil {
		return err
	}
	if after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return fmt.Errorf("image changed while signing")
	}
	m := make([]byte, manifestSize)
	copy(m, magic[:])
	binary.LittleEndian.PutUint32(m[16:20], 1)
	binary.LittleEndian.PutUint64(m[20:28], uint64(st.Size()))
	copy(m[28:], digest[:])
	// Refuse stale/existing sidecars rather than accidentally publishing a pair
	// assembled from different signing operations.
	if err := writeExclusive(path+ManifestSuffix, m, 0644); err != nil {
		return err
	}
	if err := writeExclusive(path+SignatureSuffix, ed25519.Sign(private, m), 0644); err != nil {
		_ = os.Remove(path + ManifestSuffix)
		return err
	}
	return nil
}

func Hash(r io.ReaderAt, size int64) ([32]byte, error) {
	var digest [32]byte
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(r, 0, size))
	if err != nil {
		return digest, err
	}
	if n != size {
		return digest, io.ErrUnexpectedEOF
	}
	copy(digest[:], h.Sum(nil))
	return digest, nil
}

func fetchFrom(path string, limit int64, read func(string) (io.ReadCloser, error)) ([]byte, error) {
	r, err := read(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("image metadata exceeds limit")
	}
	return b, err
}

func reader(path string) (io.ReadCloser, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		res, err := (&http.Client{Timeout: 5 * time.Minute}).Get(path)
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return nil, fmt.Errorf("image GET: HTTP %d", res.StatusCode)
		}
		return res.Body, nil
	}
	if u.Scheme == "file" {
		path = u.Path
	}
	return os.Open(path)
}

func sidecar(path, suffix string) string {
	u, err := url.Parse(path)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "file") {
		u.Path += suffix
		return u.String()
	}
	return path + suffix
}

// Open returns a sealed, authenticated file, or an ordinary read-only local
// handle for an unsigned legacy image when policy permits it.
func Open(path string, p Policy) (_ *os.File, digest [32]byte, verified bool, err error) {
	return open(path, p, reader)
}

// OpenLocal verifies a local image and its sidecars within a pinned directory.
// os.Root confines symlink resolution even if entries change during verification.
func OpenLocal(root *os.Root, name string, p Policy) (*os.File, [32]byte, bool, error) {
	p.Required = true
	return open(name, p, func(name string) (io.ReadCloser, error) {
		f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			f.Close()
			return nil, fmt.Errorf("image and sidecars must be regular files")
		}
		return f, nil
	})
}

func open(path string, p Policy, read func(string) (io.ReadCloser, error)) (_ *os.File, digest [32]byte, verified bool, err error) {
	m, me := fetchFrom(sidecar(path, ManifestSuffix), manifestSize, read)
	s, se := fetchFrom(sidecar(path, SignatureSuffix), ed25519.SignatureSize, read)
	if !p.Required && errors.Is(me, os.ErrNotExist) && errors.Is(se, os.ErrNotExist) {
		u, e := url.Parse(path)
		if e != nil {
			return nil, digest, false, e
		}
		if u.Scheme == "file" {
			path = u.Path
		}
		f, e := os.Open(path)
		return f, digest, false, e
	}
	if me != nil || se != nil {
		return nil, digest, false, fmt.Errorf("image requires detached manifest and signature: %w", errors.Join(me, se))
	}
	if len(m) != manifestSize || !bytes.Equal(m[:16], magic[:]) || binary.LittleEndian.Uint32(m[16:20]) != 1 || len(s) != ed25519.SignatureSize {
		return nil, digest, false, fmt.Errorf("invalid signed image format")
	}
	trusted := false
	for _, key := range p.TrustedKeys {
		if len(key) == ed25519.PublicKeySize && ed25519.Verify(key, m, s) {
			trusted = true
			break
		}
	}
	if !trusted {
		return nil, digest, false, fmt.Errorf("image signature has no trusted signer")
	}
	size := binary.LittleEndian.Uint64(m[20:28])
	if p.MaxBytes <= 0 {
		p.MaxBytes = 64 << 30
	}
	if size == 0 || size > uint64(p.MaxBytes) || size >= uint64(^uint64(0)>>1) {
		return nil, digest, false, fmt.Errorf("signed image length exceeds policy limit")
	}
	r, err := read(path)
	if err != nil {
		return nil, digest, false, err
	}
	defer r.Close()
	fd, err := unix.MemfdCreate("kubevm-verified-image", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, digest, false, err
	}
	f := os.NewFile(uintptr(fd), "sealed-image")
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	n, err := io.CopyBuffer(sparseWriter{f}, io.LimitReader(r, int64(size)+1), make([]byte, 128<<10))
	if err != nil {
		return nil, digest, false, err
	}
	if n != int64(size) {
		return nil, digest, false, fmt.Errorf("image length mismatch")
	}
	if err = f.Truncate(n); err != nil {
		return nil, digest, false, err
	}
	if _, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK|unix.F_SEAL_SEAL); err != nil {
		return nil, digest, false, err
	}
	digest, err = Hash(f, int64(size))
	if err != nil {
		return nil, digest, false, err
	}
	if !bytes.Equal(digest[:], m[28:]) {
		return nil, digest, false, fmt.Errorf("image SHA256 mismatch")
	}
	return f, digest, true, nil
}

type sparseWriter struct{ f *os.File }

func (w sparseWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != 0 {
			return w.f.Write(p)
		}
	}
	_, err := w.f.Seek(int64(len(p)), io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
