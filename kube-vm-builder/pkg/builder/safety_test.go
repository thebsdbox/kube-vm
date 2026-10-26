package builder

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskSizeAndExclusiveOutput(t *testing.T) {
	for _, size := range []string{"0", "-1", "9223372036854775807G", "8388608T", "garbage", "1.2G", ""} {
		if _, err := ParseDiskSize(size); err == nil {
			t.Fatalf("accepted %q", size)
		}
	}
	for size, want := range map[string]int64{"1K": 1024, " 2m ": 2 << 20, "3G": 3 << 30, "1T": 1 << 40, "42": 42} {
		got, err := ParseDiskSize(size)
		if err != nil || got != want {
			t.Errorf("%s = %d, %v", size, got, err)
		}
	}
	path := filepath.Join(t.TempDir(), "disk")
	if err := createSparseDiskImage(path, "1M"); err != nil {
		t.Fatal(err)
	}
	if err := createSparseDiskImage(path, "2M"); err == nil {
		t.Fatal("overwrote image")
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != 1<<20 {
		t.Fatalf("image changed: %v %v", info, err)
	}
}

func TestDockerErrorFramesAndStreaming(t *testing.T) {
	for _, input := range []string{
		"{\"stream\":\"step one\\n\"}\n{\"error\":\"failed RUN\"}\n",
		"{\"errorDetail\":{\"message\":\"build failed\"}}\n",
		"invalid\n",
		"{\"stream\":\"" + strings.Repeat("x", 1<<20) + "\"}\n",
	} {
		if err := consumeDockerLogs(strings.NewReader(input), io.Discard); err == nil {
			t.Fatal("Docker error accepted")
		}
	}
	var out bytes.Buffer
	if err := consumeDockerLogs(strings.NewReader("{\"stream\":\"Step 1\\n\"}\n{\"status\":\"pulling\",\"progress\":\"1/2\"}\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Step 1") || !strings.Contains(out.String(), "pulling 1/2") {
		t.Fatal("missing live logs")
	}
}

func TestDockerfileContextContainsOnlySuppliedContents(t *testing.T) {
	content := "FROM scratch\nCOPY not-uploaded /file\n"
	r, err := tarContextForDockerfile(content)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil || h.Name != "Dockerfile" {
		t.Fatalf("header %v %v", h, err)
	}
	b, err := io.ReadAll(tr)
	if err != nil || string(b) != content {
		t.Fatal("Dockerfile content changed")
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Fatal("unexpected host files in context")
	}
}

func TestCommandCancellationAndOutput(t *testing.T) {
	var log bytes.Buffer
	if err := runDiskCommand(context.Background(), &log, "sh", "-c", "printf 'stage output'; printf 'stage error' >&2"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "stage output") || !strings.Contains(log.String(), "stage error") {
		t.Fatal("command logs missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runDiskCommand(ctx, &log, "sh", "-c", "exit 0"); err == nil {
		t.Fatal("cancelled command succeeded")
	}
}

func TestFsckCorrectedSuccessButRebootFailure(t *testing.T) {
	one := exec.Command("sh", "-c", "exit 1").Run()
	two := exec.Command("sh", "-c", "exit 2").Run()
	if !correctedFilesystem("e2fsck", one) {
		t.Fatal("corrected filesystem treated as failure")
	}
	if correctedFilesystem("e2fsck", two) {
		t.Fatal("reboot-required status treated as success")
	}
	if correctedFilesystem("mkfs.ext4", one) {
		t.Fatal("format failure treated as success")
	}
}
