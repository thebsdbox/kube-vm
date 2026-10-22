package vmconfig

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/pkg/imageauth"
	"kube-vm/virtio"
)

func imagePolicyFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	private, public, base := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "base")
	if err := imageauth.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, bytes.Repeat([]byte("base"), 2048), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "true")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", public)
	t.Setenv("KUBEVM_ALLOW_UNSIGNED_SNAPSHOTS", "false")
	return base, private
}

func closeAuthDevice(d *virtio.BlockDevice) {
	switch s := d.Storage.(type) {
	case *virtio.FileStorage:
		s.File.Close()
	case *virtio.COWStorage:
		s.Overlay.Close()
		s.Base.(*virtio.FileStorage).File.Close()
	}
}

func TestImagePolicyAtStorageBoundaryAndBuild(t *testing.T) {
	base, private := imagePolicyFixture(t)
	for _, spec := range []string{base, "file:" + base, "mem:8192", "cow:" + base + "?overlay=" + filepath.Join(t.TempDir(), "overlay")} {
		for _, ro := range []bool{false, true} {
			if d, err := blockDeviceFromSpec(spec, ro); err == nil {
				closeAuthDevice(d)
				t.Fatalf("unsigned storage accepted %s ro=%t", spec, ro)
			}
		}
	}
	kernel := filepath.Join(t.TempDir(), "kernel")
	os.WriteFile(kernel, []byte("fixture"), 0600)
	if _, _, err := Build(Options{KernelPath: kernel, BlockSpecs: []string{base + ":ro"}}); err == nil {
		t.Fatal("Build bypassed image policy")
	}
	if err := imageauth.Sign(base, private); err != nil {
		t.Fatal(err)
	}
	if d, err := blockDeviceFromSpec(base, false); err == nil {
		closeAuthDevice(d)
		t.Fatal("signed raw writable disk accepted")
	}
	spec, _ := EncodeCOWBlockSpec(base, filepath.Join(t.TempDir(), "overlay"))
	cfg, _, err := Build(Options{KernelPath: kernel, BlockSpecs: []string{spec}})
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Devices[0].(*virtio.BlockDevice)
	defer closeAuthDevice(d)
	cs := d.Storage.(*virtio.COWStorage)
	if _, ok := cs.Base.(*virtio.FileStorage).VerifiedDigest(); !ok {
		t.Fatal("base not authenticated")
	}
	if _, err := cs.WriteAt([]byte("guest"), 0); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(base, []byte("host replacement"), 0600)
	b := make([]byte, 4)
	if _, err := cs.ReadAt(b, 4096); err != nil || string(b) != "base" {
		t.Fatal("running base follows host edits")
	}
}

func TestSnapshotPolicyRejectsBothEntryPointsAndRequiresOperatorOptIn(t *testing.T) {
	imagePolicyFixture(t)
	path, state := snapshotFixture(t)
	addSnapshotAsset(t, path, state, make([]byte, 8192), false, false)
	for _, opts := range []Options{{SnapshotPath: path}, {Snapshot: state, SnapshotPath: path}} {
		if _, _, err := Build(opts); err == nil {
			t.Fatal("snapshot bypass accepted")
		}
	}
	t.Setenv("KUBEVM_ALLOW_UNSIGNED_SNAPSHOTS", "true")
	cfg, _, err := Build(Options{SnapshotPath: path, Snapshot: state})
	if err != nil {
		t.Fatal(err)
	}
	defer closeRestoredConfig(t, cfg)
	for _, d := range cfg.Devices {
		if b, ok := d.(*virtio.BlockDevice); ok {
			if _, authenticated := b.Storage.(*virtio.FileStorage).VerifiedDigest(); authenticated {
				t.Fatal("snapshot incorrectly claims image authentication")
			}
		}
	}
}

func TestRemoteStartupAndCOWUseSealedFullBlob(t *testing.T) {
	base, private := imagePolicyFixture(t)
	if err := imageauth.Sign(base, private); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(base)
	manifest, _ := os.ReadFile(base + ".manifest")
	sig, _ := os.ReadFile(base + ".sig")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" || r.Method != "GET" {
			t.Error("remote range access")
		}
		switch r.URL.Path {
		case "/disk":
			w.Write(data)
		case "/disk.manifest":
			w.Write(manifest)
		case "/disk.sig":
			w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, spec := range []string{server.URL + "/disk", "cow:" + server.URL + "/disk?overlay=" + filepath.Join(t.TempDir(), "overlay")} {
		d, err := blockDeviceFromSpec(spec, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := d.Storage.(*virtio.HTTPStorage); ok {
			t.Fatal("range backend used")
		}
		b := make([]byte, 4)
		if _, err := d.Storage.ReadAt(b, 0); err != nil || string(b) != "base" {
			t.Fatal("incorrect remote bytes")
		}
		if !d.ReadOnly {
			if _, err := d.Storage.(io.WriterAt).WriteAt([]byte("cow!"), 0); err != nil {
				t.Fatal(err)
			}
		}
		closeAuthDevice(d)
	}
	if d, err := blockDeviceFromSpec(server.URL+"/unsigned", false); err == nil {
		closeAuthDevice(d)
		t.Fatal("unsigned remote accepted")
	}
}

func TestLegacyOverlayPolicyForSignedBase(t *testing.T) {
	base, private := imagePolicyFixture(t)
	if err := imageauth.Sign(base, private); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "legacy")
	header := make([]byte, 32)
	copy(header, "kubevm-cow-v1")
	binary.LittleEndian.PutUint32(header[16:], 1)
	binary.LittleEndian.PutUint32(header[20:], 4096)
	binary.LittleEndian.PutUint64(header[24:], 8192)
	if err := os.WriteFile(overlay, header, 0600); err != nil {
		t.Fatal(err)
	}
	spec, _ := EncodeCOWBlockSpec(base, overlay)
	if d, err := blockDeviceFromSpec(spec, false); err == nil {
		closeAuthDevice(d)
		t.Fatal("enforced policy accepted unbound overlay")
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "false")
	d, err := blockDeviceFromSpec(spec, false)
	if err != nil {
		t.Fatal("optional legacy compatibility failed:", err)
	}
	closeAuthDevice(d)
}
