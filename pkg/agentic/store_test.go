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

func TestRedactorHandlesEscapeSequences(t *testing.T) {
	const secret = "sk-ant-0123456789"
	r := NewRedactor(map[string][]byte{"key": []byte(secret)})
	for _, tc := range []struct{ in, want string }{
		{"plain text", "plain text"},
		{"\x1b[1mplain\x1b[0m " + secret, "\x1b[1mplain\x1b[0m [REDACTED:key]"},
		// grep --color highlighting the start of a match.
		{"x=\x1b[01;31m\x1b[Ksk-ant-\x1b[m\x1b[K0123456789\n", "x=\x1b[01;31m\x1b[K[REDACTED:key]\x1b[m\x1b[K\n"},
		// Syntax highlighting splitting the value, then resetting.
		{"\x1b[32msk\x1b[33m-ant-01234\x1b[38;2;1;2;3m56789\x1b[0m!", "\x1b[32m[REDACTED:key]\x1b[33m\x1b[38;2;1;2;3m\x1b[0m!"},
		// A hyperlink to the value and a charset switch inside it.
		{"\x1b]8;;https://example.com/?k=" + secret + "\x1b\\link\x1b]8;;\x07", "\x1b]8;;https://example.com/?k=[REDACTED:key]\x1b\\link\x1b]8;;\x07"},
		{"sk-ant-\x1b(B0123456789", "[REDACTED:key]\x1b(B"},
		// A malformed sequence does not hide the value.
		{"\x1b[12\x01sk-ant-0123456789", "\x1b[12\x01[REDACTED:key]"},
	} {
		if got := r.String(tc.in); got != tc.want {
			t.Errorf("String(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// An unterminated string sequence ends after its bound, so the text that
	// follows is still checked.
	long := "\x1b]0;" + strings.Repeat("t", maxStringSeq) + "sk-ant-\x1b[m0123456789"
	if got := r.String(long); strings.Contains(got, "0123456789") {
		t.Errorf("value after an overlong sequence not redacted: %q", got[len(got)-40:])
	}
}

func TestRedactingWriterHandlesSecretsSplitByEscapes(t *testing.T) {
	r := NewRedactor(map[string][]byte{"key": []byte("sk-ant-0123456789")})
	input := "a \x1b[01;31m\x1b[Ksk-ant-\x1b[m\x1b[K0123\x1b[1m456789\x1b[0m b \x1b]8;;http://h/sk-ant-0123456789\x1b\\x\x1b]8;;\x1b\\ end"
	want := "a \x1b[01;31m\x1b[K[REDACTED:key]\x1b[m\x1b[K\x1b[1m\x1b[0m b \x1b]8;;http://h/[REDACTED:key]\x1b\\x\x1b]8;;\x1b\\ end"
	// Every chunk size splits the value and the sequences at different points.
	for size := 1; size <= len(input); size++ {
		var out bytes.Buffer
		w := r.Writer(&out)
		for i := 0; i < len(input); i += size {
			if _, err := w.Write([]byte(input[i:min(i+size, len(input))])); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Fatalf("chunk size %d: got %q, want %q", size, out.String(), want)
		}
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
