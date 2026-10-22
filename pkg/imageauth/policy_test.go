package imageauth

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestElevatedPolicyIgnoresCallerEnvironment(t *testing.T) {
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "false")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", "/caller/key")
	t.Setenv("KUBEVM_ALLOW_UNSIGNED_SNAPSHOTS", "true")
	t.Setenv("KUBEVM_IMAGE_MAX_BYTES", "invalid")
	operator := Policy{Required: true, TrustedKeys: []ed25519.PublicKey{make([]byte, 32)}, MaxBytes: 8192}
	calls := 0
	load := func() (Policy, error) { calls++; return operator, nil }
	p, err := policyForIdentity(true, nil, load)
	if err != nil || !p.Required || p.AllowSnapshots || p.MaxBytes != 8192 || calls != 1 {
		t.Fatalf("caller environment affected elevated policy: %+v %v", p, err)
	}
	if _, err := policyForIdentity(true, []string{"/caller/key"}, load); err == nil {
		t.Fatal("caller trusted key accepted in elevated mode")
	}
	sentinel := errors.New("missing operator policy")
	if _, err := policyForIdentity(true, nil, func() (Policy, error) { return Policy{}, sentinel }); !errors.Is(err, sentinel) {
		t.Fatal("missing privileged policy did not fail closed")
	}
}

func TestPrivilegedPolicyStrictParsing(t *testing.T) {
	key := strings.Repeat("00", 32)
	valid := `{"required":true,"trusted_keys":["` + key + `"],"max_bytes":8192}`
	p, err := decodePrivilegedPolicy(strings.NewReader(valid))
	if err != nil || !p.Required || p.MaxBytes != 8192 || len(p.TrustedKeys) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err := decodePrivilegedPolicy(strings.NewReader(`{"required":false}`)); err != nil || p.Required {
		t.Fatal("explicit operator legacy policy rejected")
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"required":true}`, `{"required":null}`,
		`{"required":false,"required":true}`, `{"required":false,"unknown":true}`,
		`{"required":false} {}`, `{"required":false,"max_bytes":0}`,
		`{"required":false,"max_bytes":9223372036854775807}`,
		`{"required":false,"trusted_keys":["bad"]}`,
		`{"required":false,"allow_unsigned_snapshots":null}`,
		strings.Repeat(" ", 16385),
	} {
		if _, err := decodePrivilegedPolicy(strings.NewReader(raw)); err == nil {
			t.Fatalf("invalid privileged policy accepted: %.100s", raw)
		}
	}
}

func TestPrivilegedPolicyRequiresProtectedOwnerAndModes(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "policy"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Chmod(0666); err != nil {
		t.Fatal(err)
	}
	if err := protectedRootFile(file, false); err == nil {
		t.Fatal("writable policy accepted")
	}
	if err := file.Chmod(0600); err != nil {
		t.Fatal(err)
	}
	err = protectedRootFile(file, false)
	if os.Geteuid() == 0 && err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 && err == nil {
		t.Fatal("non-root policy accepted")
	}
	if err := protectedRootFile(file, true); err == nil {
		t.Fatal("non-directory ancestor accepted")
	}
}

func TestKeygenFailureDoesNotLeavePrivateMaterial(t *testing.T) {
	dir := t.TempDir()
	private, public := filepath.Join(dir, "private"), filepath.Join(dir, "public")
	if err := os.WriteFile(public, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Keygen(private, public); err == nil {
		t.Fatal("overwrote existing public key")
	}
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatal("failed keygen left a private key")
	}
}
