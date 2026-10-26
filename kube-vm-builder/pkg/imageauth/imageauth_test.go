package imageauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestSigningPR9FormatAndTampering(t *testing.T) {
	dir := t.TempDir()
	key, pub, image := filepath.Join(dir, "key"), filepath.Join(dir, "pub"), filepath.Join(dir, "disk.img")
	if err := Keygen(key, pub); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(key)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("private key permissions: %v %v", st, err)
	}
	if err := Keygen(key, pub); err == nil {
		t.Fatal("key overwrite accepted")
	}
	data := []byte("complete logical disk contents")
	if err := os.WriteFile(image, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(image, key); err != nil {
		t.Fatal(err)
	}
	m, err := os.ReadFile(image + ManifestSuffix)
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.ReadFile(image + SignatureSuffix)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	if len(m) != 60 || !bytes.Equal(m[:16], []byte("kubevm-image\x00\x00\x00\x00")) || binary.LittleEndian.Uint32(m[16:20]) != 1 || binary.LittleEndian.Uint64(m[20:28]) != uint64(len(data)) || !bytes.Equal(m[28:], digest[:]) {
		t.Fatalf("manifest differs from PR #9: %x", m)
	}
	public, err := ReadPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 64 || !ed25519.Verify(public, m, s) {
		t.Fatal("signature does not verify")
	}
	if err := Verify(image, pub); err != nil {
		t.Fatal(err)
	}
	if err := Sign(image, key); err == nil {
		t.Fatal("stale sidecars accepted")
	}
	for _, part := range []string{"", ".manifest", ".sig"} {
		t.Run("tamper"+part, func(t *testing.T) {
			path := image + part
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tampered := bytes.Clone(original)
			tampered[len(tampered)-1] ^= 1
			if err := os.WriteFile(path, tampered, 0600); err != nil {
				t.Fatal(err)
			}
			if err := Verify(image, pub); err == nil {
				t.Fatal("tampering accepted")
			}
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
		})
	}
	otherKey, otherPub := filepath.Join(dir, "other"), filepath.Join(dir, "other.pub")
	if err := Keygen(otherKey, otherPub); err != nil {
		t.Fatal(err)
	}
	if err := Verify(image, otherPub); err == nil {
		t.Fatal("untrusted key accepted")
	}
}

func TestSigningSafety(t *testing.T) {
	dir := t.TempDir()
	key, pub := filepath.Join(dir, "key"), filepath.Join(dir, "pub")
	if err := Keygen(key, pub); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(empty, key); err == nil {
		t.Fatal("empty image signed")
	}
	if err := Sign(dir, key); err == nil {
		t.Fatal("directory signed")
	}
	image := filepath.Join(dir, "image")
	if err := os.WriteFile(image, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := SignContext(ctx, image, key); err == nil {
		t.Fatal("cancelled signing succeeded")
	}
	// A preexisting signature must not leave a newly-created manifest behind.
	if err := os.WriteFile(image+SignatureSuffix, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(image, key); err == nil {
		t.Fatal("signature overwrite accepted")
	}
	if _, err := os.Stat(image + ManifestSuffix); !os.IsNotExist(err) {
		t.Fatal("manifest not rolled back")
	}
	b, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := hex.DecodeString(string(bytes.TrimSpace(b)))
	if err != nil {
		t.Fatal(err)
	}
	private[len(private)-1] ^= 1
	if err := os.WriteFile(key, []byte(hex.EncodeToString(private)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(image, key); err == nil {
		t.Fatal("inconsistent private key accepted")
	}
}
