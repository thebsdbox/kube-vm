package kubevm

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/pkg/imageauth"
	"kube-vm/webui"
)

func TestWebImageVerificationBusy(t *testing.T) {
	s := &vmServer{}
	s.imageVerifyMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := s.verifyBaseDisk("not opened while busy")
		done <- err
	}()
	err := <-done
	s.imageVerifyMu.Unlock()
	if !errors.Is(err, webui.ErrImageVerificationBusy) {
		t.Fatalf("concurrent verification: %v", err)
	}
	if _, err := s.verifyBaseDisk("unknown"); err == nil || errors.Is(err, webui.ErrImageVerificationBusy) {
		t.Fatalf("verification after release: %v", err)
	}
	if !s.imageVerifyMu.TryLock() {
		t.Fatal("failed verification did not release the gate")
	}
	s.imageVerifyMu.Unlock()
}

func TestWebImageVerification(t *testing.T) {
	// Keep test artifacts in the repository workspace, not the system temp dir.
	root, err := os.MkdirTemp(".", ".image-verification-")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	bases := filepath.Join(root, "bases")
	if err := os.Mkdir(bases, 0700); err != nil {
		t.Fatal(err)
	}
	private, public := filepath.Join(root, "private"), filepath.Join(root, "public")
	if err := imageauth.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBE_VM_BASE_DISK_DIR", bases)
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", public)
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "false")
	t.Setenv("KUBEVM_IMAGE_MAX_BYTES", "4096")
	t.Setenv("KUBEVM_ALLOW_UNSIGNED_SNAPSHOTS", "false")
	s := &vmServer{}
	p, err := s.imagePolicy()
	if err != nil || p.Required || p.TrustedKeys != 1 || p.MaxBytes != 4096 || p.AllowSnapshots {
		t.Fatalf("policy %+v: %v", p, err)
	}
	write := func(path string, bytes []byte) {
		t.Helper()
		if err := os.WriteFile(path, bytes, 0600); err != nil {
			t.Fatal(err)
		}
	}
	image := filepath.Join(bases, "image")
	data := []byte("authenticated image bytes")
	write(image, data)
	if _, err := s.verifyBaseDisk(image); err == nil {
		t.Fatal("unsigned image accepted under optional startup policy")
	}
	if err := imageauth.Sign(image, private); err != nil {
		t.Fatal(err)
	}
	result, err := s.verifyBaseDisk(image)
	if err != nil || !result.Verified || result.Length != int64(len(data)) || result.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatalf("verification %+v: %v", result, err)
	}
	for _, suffix := range []string{imageauth.ManifestSuffix, imageauth.SignatureSuffix} {
		t.Run("missing "+suffix, func(t *testing.T) {
			path := image + suffix
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.verifyBaseDisk(image); err == nil {
				t.Fatal("missing sidecar accepted")
			}
			write(path, original)
		})
	}
	t.Run("wrong signer", func(t *testing.T) {
		otherPrivate, otherPublic := filepath.Join(root, "other-private"), filepath.Join(root, "other-public")
		if err := imageauth.Keygen(otherPrivate, otherPublic); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", otherPublic)
		if _, err := s.verifyBaseDisk(image); err == nil {
			t.Fatal("wrong key accepted")
		}
	})
	t.Run("no trust", func(t *testing.T) {
		t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", "")
		if _, err := s.verifyBaseDisk(image); err == nil {
			t.Fatal("no trusted keys accepted")
		}
	})
	for _, suffix := range []string{"", imageauth.ManifestSuffix, imageauth.SignatureSuffix} {
		t.Run("symlink escape "+suffix, func(t *testing.T) {
			path := image + suffix
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(root, "outside")
			write(outside, original)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.verifyBaseDisk(image); err == nil {
				t.Fatal("escaping symlink accepted")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			write(path, original)
		})
	}
	for _, path := range []string{filepath.Join(bases, "missing"), filepath.Join(root, "outside"), filepath.Join(bases, "../outside"), "http://localhost/image", image + imageauth.ManifestSuffix} {
		if _, err := s.verifyBaseDisk(path); err == nil {
			t.Fatalf("unknown base %q accepted", path)
		}
	}
	tampered := append([]byte(nil), data...)
	tampered[0] ^= 1
	write(image, tampered)
	if _, err := s.verifyBaseDisk(image); err == nil {
		t.Fatal("tampered image accepted")
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "invalid")
	if _, err := s.imagePolicy(); err == nil {
		t.Fatal("invalid policy accepted")
	}
}
