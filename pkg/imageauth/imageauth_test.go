package imageauth

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

func signedFixture(t *testing.T) (string, Policy) {
	t.Helper()
	dir := t.TempDir()
	private, public := filepath.Join(dir, "private"), filepath.Join(dir, "public")
	if err := Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "image")
	if err := os.WriteFile(path, bytes.Repeat([]byte("image"), 2048), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Sign(path, private); err != nil {
		t.Fatal(err)
	}
	key, err := ReadPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return path, Policy{Required: true, TrustedKeys: []ed25519.PublicKey{key}, MaxBytes: 1 << 20}
}

func TestRejectInvalidSignedImages(t *testing.T) {
	for _, tc := range []string{"tamper", "truncate", "extend", "missing-signature", "missing-manifest", "wrong-key", "untrusted", "bad-signature", "extra-manifest", "extra-signature", "version", "magic", "limit"} {
		t.Run(tc, func(t *testing.T) {
			path, p := signedFixture(t)
			edit := func(suffix string, mutate func([]byte) []byte) {
				b, err := os.ReadFile(path + suffix)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+suffix, mutate(b), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch tc {
			case "tamper":
				edit("", func(b []byte) []byte { b[4000] ^= 1; return b })
			case "truncate":
				edit("", func(b []byte) []byte { return b[:len(b)-1] })
			case "extend":
				edit("", func(b []byte) []byte { return append(b, 0) })
			case "missing-signature":
				os.Remove(path + SignatureSuffix)
			case "missing-manifest":
				os.Remove(path + ManifestSuffix)
			case "wrong-key":
				p.TrustedKeys = []ed25519.PublicKey{make([]byte, 32)}
			case "untrusted":
				p.TrustedKeys = nil
			case "bad-signature":
				edit(SignatureSuffix, func(b []byte) []byte { b[0] ^= 1; return b })
			case "extra-manifest":
				edit(ManifestSuffix, func(b []byte) []byte { return append(b, 0) })
			case "extra-signature":
				edit(SignatureSuffix, func(b []byte) []byte { return append(b, 0) })
			case "version":
				edit(ManifestSuffix, func(b []byte) []byte { binary.LittleEndian.PutUint32(b[16:], 2); return b })
			case "magic":
				edit(ManifestSuffix, func(b []byte) []byte { b[0] ^= 1; return b })
			case "limit":
				p.MaxBytes = 5
			}
			if f, _, _, err := Open(path, p); err == nil {
				f.Close()
				t.Fatal("accepted invalid image")
			}
		})
	}
}

func TestSealedStorageResistsHostMutation(t *testing.T) {
	path, p := signedFixture(t)
	original, _ := os.ReadFile(path)
	f, digest, verified, err := Open(path, p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !verified || digest != sha256.Sum256(original) {
		t.Fatal("incorrect digest")
	}
	seals, err := unix.FcntlInt(f.Fd(), unix.F_GET_SEALS, 0)
	want := unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	if err != nil || seals&want != want {
		t.Fatalf("missing seals: %x %v", seals, err)
	}
	if _, err := f.WriteAt([]byte("x"), 0); err == nil {
		t.Fatal("sealed image writable")
	}
	for _, size := range []int64{1, int64(len(original) + 1)} {
		if f.Truncate(size) == nil {
			t.Fatal("sealed size mutable")
		}
	}
	if err := os.WriteFile(path, []byte("host edit"), 0600); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(original))
	if _, err := f.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatal("host mutation changed guest bytes")
	}
}

func TestSparseLogicalHash(t *testing.T) {
	dir := t.TempDir()
	private, public, path := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "sparse")
	if err := Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const size = 8 << 20
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte("tail"), size-4)
	f.Close()
	if err := Sign(path, private); err != nil {
		t.Fatal(err)
	}
	key, _ := ReadPublicKey(public)
	sealed, digest, _, err := Open(path, Policy{Required: true, TrustedKeys: []ed25519.PublicKey{key}})
	if err != nil {
		t.Fatal(err)
	}
	defer sealed.Close()
	logical := make([]byte, size)
	copy(logical[size-4:], "tail")
	if digest != sha256.Sum256(logical) {
		t.Fatal("holes were not hashed as logical zero bytes")
	}
	info, err := sealed.Stat()
	if err != nil || info.Size() != size {
		t.Fatal("wrong sealed length")
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(sealed.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	if st.Blocks*512 >= size {
		t.Fatal("zero holes consumed full storage")
	}
}

func TestRemoteFullDownloadStableAndBounded(t *testing.T) {
	path, p := signedFixture(t)
	data, _ := os.ReadFile(path)
	manifest, _ := os.ReadFile(path + ManifestSuffix)
	sig, _ := os.ReadFile(path + SignatureSuffix)
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		if r.Method != "GET" || r.Header.Get("Range") != "" {
			t.Error("range or HEAD used")
		}
		switch r.URL.Path {
		case "/image":
			w.Write(data)
		case "/image.manifest":
			w.Write(manifest)
		case "/image.sig":
			w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	f, _, _, err := Open(server.URL+"/image", p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	mu.Lock()
	data = []byte("replacement")
	count := requests
	mu.Unlock()
	b := make([]byte, 5)
	for i := 0; i < 3; i++ {
		if _, err := f.ReadAt(b, 0); err != nil || string(b) != "image" {
			t.Fatal("unstable remote image")
		}
	}
	mu.Lock()
	if requests != count || count != 3 {
		t.Errorf("remote reread: %d requests", requests)
	}
	mu.Unlock()
	if f, _, _, err := Open(server.URL+"/image", p); err == nil {
		f.Close()
		t.Fatal("remote substitute accepted")
	}
}

func TestUnsignedCompatibilityAndPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy")
	os.WriteFile(path, []byte("legacy"), 0600)
	f, _, verified, err := Open(path, Policy{})
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if verified {
		t.Fatal("unsigned image authenticated")
	}
	if f, _, _, err := Open(path, Policy{Required: true}); err == nil {
		f.Close()
		t.Fatal("missing signatures accepted")
	}
	os.WriteFile(path+ManifestSuffix, []byte("bad"), 0600)
	if f, _, _, err := Open(path, Policy{}); err == nil {
		f.Close()
		t.Fatal("partial signature silently downgraded")
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "true")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", "")
	if _, err := PolicyFromEnv(); err == nil {
		t.Fatal("enforcement without keys accepted")
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "maybe")
	if _, err := PolicyFromEnv(); err == nil {
		t.Fatal("malformed policy accepted")
	}
}
