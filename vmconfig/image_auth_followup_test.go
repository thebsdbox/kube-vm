package vmconfig

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"kube-vm/pkg/imageauth"
	"kube-vm/virtio"
)

func TestOptionalPolicyRejectsSignedWritableRaw(t *testing.T) {
	for _, state := range []string{"signed", "tampered", "manifest-only", "signature-only", "unsigned"} {
		t.Run(state, func(t *testing.T) {
			base, private := imagePolicyFixture(t)
			t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "false")
			if state != "unsigned" {
				if err := imageauth.Sign(base, private); err != nil {
					t.Fatal(err)
				}
			}
			switch state {
			case "tampered":
				if err := os.WriteFile(base, bytes.Repeat([]byte("evil"), 2048), 0600); err != nil {
					t.Fatal(err)
				}
			case "manifest-only":
				if err := os.Remove(base + imageauth.SignatureSuffix); err != nil {
					t.Fatal(err)
				}
			case "signature-only":
				if err := os.Remove(base + imageauth.ManifestSuffix); err != nil {
					t.Fatal(err)
				}
			}
			for _, spec := range []string{base, (&url.URL{Scheme: "file", Path: base}).String()} {
				d, err := blockDeviceFromSpec(spec, false)
				if state != "unsigned" {
					if err == nil {
						closeAuthDevice(d)
						t.Fatal("signed/partial writable image accepted")
					}
					continue
				}
				if err != nil {
					t.Fatal("unsigned legacy writable storage rejected:", err)
				}
				if _, err := d.Storage.(*virtio.FileStorage).WriteAt([]byte("guest"), 0); err != nil {
					t.Fatal("legacy storage not writable:", err)
				}
				closeAuthDevice(d)
			}
		})
	}
}

func TestRemoteCOWPreservesBaseQuery(t *testing.T) {
	base, private := imagePolicyFixture(t)
	if err := imageauth.Sign(base, private); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(base)
	manifest, _ := os.ReadFile(base + imageauth.ManifestSuffix)
	signature, _ := os.ReadFile(base + imageauth.SignatureSuffix)
	const query = "version=example%2Bvalue%3D&layout=one"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.RawQuery != query {
			t.Error("remote base query was changed or lost")
			http.Error(w, "incorrect query", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/base":
			w.Write(data)
		case "/base.manifest":
			w.Write(manifest)
		case "/base.sig":
			w.Write(signature)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	baseURL := server.URL + "/base?" + query
	canonical, err := EncodeCOWBlockSpec(baseURL, filepath.Join(t.TempDir(), "canonical.overlay"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(canonical)
	if err != nil || parsed.Query().Get("base") != baseURL {
		t.Fatal("canonical encoding did not preserve complete base URL")
	}
	merged, err := MergeBlockSpecs(nil, []string{baseURL + "=" + filepath.Join(t.TempDir(), "cli.overlay")})
	if err != nil {
		t.Fatal(err)
	}
	legacy := "cow:" + baseURL + "&overlay=" + url.QueryEscape(filepath.Join(t.TempDir(), "legacy.overlay"))
	for _, spec := range []string{canonical, merged[0], legacy} {
		d, err := blockDeviceFromSpec(spec, false)
		if err != nil {
			t.Fatal("query-bearing remote COW could not open")
		}
		b := make([]byte, 4)
		if _, err := d.Storage.ReadAt(b, 0); err != nil || string(b) != "base" {
			t.Fatal("incorrect remote base bytes")
		}
		closeAuthDevice(d)
	}
	if requests != 9 {
		t.Fatalf("expected three full fetches per open, got %d", requests)
	}
}
