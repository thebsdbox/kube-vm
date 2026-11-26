package agentic

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultSealsValuesAndReopens(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	value := []byte("ghp_supersecretvalue123")
	secret, _, err := v.Put("copilot", "COPILOT_GITHUB_TOKEN", "test", value)
	if err != nil {
		t.Fatal(err)
	}
	if secret.Fingerprint == "" || strings.Contains(secret.Fingerprint, string(value)) {
		t.Fatalf("unexpected fingerprint %q", secret.Fingerprint)
	}
	for _, name := range []string{vaultFile, vaultKeyFile} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v, want 0600", name, info.Mode().Perm())
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, vaultFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, value) {
		t.Fatal("vault file contains the plaintext value")
	}

	reopened, err := OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, meta, err := reopened.reveal("copilot")
	if err != nil || !bytes.Equal(got, value) || meta.Fingerprint != secret.Fingerprint {
		t.Fatalf("reveal = %q, %+v, %v", got, meta, err)
	}

	// A different key must not decrypt the vault.
	if err := os.WriteFile(filepath.Join(dir, vaultKeyFile), bytes.Repeat([]byte{1}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenVault(dir); err == nil {
		t.Fatal("vault opened with the wrong key")
	}
}

func TestValidateEnvNameRejectsReservedVariables(t *testing.T) {
	for _, env := range []string{"PATH", "LD_PRELOAD", "BASH_ENV", "GIT_SSH_COMMAND", "KUBE_VM_AGENT_RUN_ID", "lower", "1BAD"} {
		if ValidateEnvName(env) == nil {
			t.Errorf("%s accepted", env)
		}
	}
	for _, env := range []string{"ANTHROPIC_API_KEY", "COPILOT_GITHUB_TOKEN", "_X"} {
		if err := ValidateEnvName(env); err != nil {
			t.Errorf("%s rejected: %v", env, err)
		}
	}
}

func TestAuditVerifyDetectsTampering(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenAuditLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"prompt.submitted", "prompt.finished", "shell.opened"} {
		if _, err := a.Append("as-1", "web:127.0.0.1", typ, map[string]any{"n": 1}); err != nil {
			t.Fatal(err)
		}
	}
	if r := a.Verify(); !r.Valid || r.Events != 3 {
		t.Fatalf("verify = %+v", r)
	}
	if got := a.Events("as-1", 2); len(got) != 2 || got[1].Type != "shell.opened" {
		t.Fatalf("events = %+v", got)
	}
	a.Close()

	// Reopening continues the chain.
	a, err = OpenAuditLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if e, err := a.Append("", "system", "x", nil); err != nil || e.Seq != 4 {
		t.Fatalf("append after reopen = %+v, %v", e, err)
	}
	a.Close()

	path := filepath.Join(dir, auditFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Replace(raw, []byte(`"prompt.finished"`), []byte(`"prompt.deleted!"`), 1)
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err = OpenAuditLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if r := a.Verify(); r.Valid || r.FirstBadSeq != 2 {
		t.Fatalf("tampered verify = %+v", r)
	}
}

func TestRedactingWriterHandlesSplitSecrets(t *testing.T) {
	r := NewRedactor(map[string][]byte{"key": []byte("sk-ant-0123456789"), "short": []byte("abc")})
	var out bytes.Buffer
	w := r.Writer(&out)
	input := "token=sk-ant-0123456789 again sk-ant-0123456789 abc"
	for i := 0; i < len(input); i += 3 {
		if _, err := w.Write([]byte(input[i:min(i+3, len(input))])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want := "token=[REDACTED:key] again [REDACTED:key] abc"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestReadLogStopsAtUTF8Boundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	l, err := createLog(path)
	if err != nil {
		t.Fatal(err)
	}
	euro := []byte("€")
	l.Write(append([]byte("a"), euro[:2]...))
	data, next, err := readLog(path, 0, false)
	if err != nil || data != "a" || next != 1 {
		t.Fatalf("partial read = %q, %d, %v", data, next, err)
	}
	l.Write(euro[2:])
	l.Close()
	data, next, err = readLog(path, next, true)
	if err != nil || data != "€" || next != 4 {
		t.Fatalf("completed read = %q, %d, %v", data, next, err)
	}
}
