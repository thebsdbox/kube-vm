// Package imageauth implements the signing format from kube-vm PR #9.
// It does not install or enforce VM runtime verification policy.
package imageauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const ManifestSuffix = ".manifest"
const SignatureSuffix = ".sig"
const manifestSize = 60

var magic = [16]byte{'k', 'u', 'b', 'e', 'v', 'm', '-', 'i', 'm', 'a', 'g', 'e'}

func Elevated() bool { return os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() }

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
		return nil, fmt.Errorf("invalid Ed25519 key (want %d hex bytes)", size)
	}
	return b, nil
}

func ReadPublicKey(path string) (ed25519.PublicKey, error) {
	b, err := readKey(path, ed25519.PublicKeySize)
	return ed25519.PublicKey(b), err
}

func Keygen(privatePath, publicPath string) error {
	if Elevated() {
		return fmt.Errorf("key generation is unavailable in setuid/setgid mode")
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

func Sign(path, keyPath string) error { return SignContext(context.Background(), path, keyPath) }

func SignContext(ctx context.Context, path, keyPath string) error {
	if Elevated() {
		return fmt.Errorf("image signing is unavailable in setuid/setgid mode")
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
	digest, err := hash(ctx, f, st.Size())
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
	if err := writeExclusive(path+ManifestSuffix, m, 0644); err != nil {
		return err
	}
	if err := writeExclusive(path+SignatureSuffix, ed25519.Sign(private, m), 0644); err != nil {
		_ = os.Remove(path + ManifestSuffix)
		return err
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func hash(ctx context.Context, r io.ReaderAt, size int64) ([32]byte, error) {
	var digest [32]byte
	h := sha256.New()
	n, err := io.Copy(h, contextReader{ctx, io.NewSectionReader(r, 0, size)})
	if err != nil {
		return digest, err
	}
	if n != size {
		return digest, io.ErrUnexpectedEOF
	}
	copy(digest[:], h.Sum(nil))
	return digest, nil
}

// Verify is an offline integrity check, not a VM launch authorization boundary.
func Verify(path, publicPath string) error {
	key, err := ReadPublicKey(publicPath)
	if err != nil {
		return err
	}
	read := func(path string, size int64) ([]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, size+1))
	}
	m, err := read(path+ManifestSuffix, manifestSize)
	if err != nil {
		return err
	}
	s, err := read(path+SignatureSuffix, ed25519.SignatureSize)
	if err != nil {
		return err
	}
	if len(m) != manifestSize || !bytes.Equal(m[:16], magic[:]) || binary.LittleEndian.Uint32(m[16:20]) != 1 ||
		len(s) != ed25519.SignatureSize || !ed25519.Verify(key, m, s) {
		return fmt.Errorf("invalid signed image format or signature")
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
	if !st.Mode().IsRegular() || st.Size() <= 0 || uint64(st.Size()) != binary.LittleEndian.Uint64(m[20:28]) {
		return fmt.Errorf("image length mismatch")
	}
	digest, err := hash(context.Background(), f, st.Size())
	if err != nil {
		return err
	}
	if !bytes.Equal(digest[:], m[28:]) {
		return fmt.Errorf("image SHA256 mismatch")
	}
	return nil
}
