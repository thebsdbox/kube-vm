package webui

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runNodeModule executes script as an ES module under node with the DOM shim
// from testdata/dom-shim.mjs preloaded. Inside the script "@js/" resolves to
// the embedded web UI modules in static/js/ and "@shim" to the DOM shim, and
// `assert` is node:assert/strict. The test is skipped when node is missing.
func runNodeModule(t *testing.T, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; skipping web UI JavaScript test")
	}
	jsDir, err := filepath.Abs(filepath.Join("static", "js"))
	if err != nil {
		t.Fatal(err)
	}
	shim, err := filepath.Abs(filepath.Join("testdata", "dom-shim.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	fileURL := func(p string) string { return (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String() }
	replacer := strings.NewReplacer("'@js/", "'"+fileURL(jsDir)+"/", "'@shim'", "'"+fileURL(shim)+"'")
	body := "import '@shim';\nimport assert from 'node:assert/strict';\n" + script + "\nprocess.exit(0);\n"
	body = replacer.Replace(body)

	runDir := filepath.Join("testdata", ".jsrun")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(runDir, "run-*.mjs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Remove(f.Name())
		os.Remove(runDir) // only succeeds once the directory is empty
	})
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--no-warnings", f.Name())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node script failed: %v\n%s", err, out)
	}
}
