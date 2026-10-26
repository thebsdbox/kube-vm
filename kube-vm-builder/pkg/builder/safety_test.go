package builder

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	containerpkg "github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/pkg/stdcopy"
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

func TestDockerBuildHeredocs(t *testing.T) {
	ctx := context.Background()
	cli, err := newDockerClient()
	if err != nil {
		t.Skipf("Docker daemon unavailable: %v", err)
	}
	defer cli.Close()
	if _, err := cli.Ping(ctx); err != nil {
		t.Skipf("Docker daemon unavailable: %v", err)
	}
	if _, _, err := cli.ImageInspectWithRaw(ctx, "busybox:latest"); err != nil {
		t.Skipf("busybox:latest not cached: %v", err)
	}

	tag := fmt.Sprintf("kube-vm-heredoc-test:%d", os.Getpid())
	t.Cleanup(func() { _, _ = cli.ImageRemove(ctx, tag, image.RemoveOptions{}) })
	dockerfile := `FROM busybox:latest
ARG UP_NAME=progress
RUN <<EOF cat >> /tmp/php.ini
session.upload_progress.name = "${UP_NAME}"
EOF
RUN true
RUN <<EOF cat >> /tmp/nginx.conf
server {
    location / {
        try_files \$uri \$uri/ =404;
    }
}
EOF
`
	var log bytes.Buffer
	if err := dockerBuildImage(ctx, tag, dockerfile, false, &log); err != nil {
		t.Fatalf("build heredoc Dockerfile: %v\n%s", err, log.String())
	}
	c, err := cli.ContainerCreate(ctx, &containerpkg.Config{
		Image: tag,
		Cmd:   []string{"cat", "/tmp/php.ini", "/tmp/nginx.conf"},
	}, &containerpkg.HostConfig{NetworkMode: "none"}, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer cli.ContainerRemove(ctx, c.ID, containerpkg.RemoveOptions{Force: true})
	if err := cli.ContainerStart(ctx, c.ID, containerpkg.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	done, waitErr := cli.ContainerWait(ctx, c.ID, containerpkg.WaitConditionNotRunning)
	select {
	case err := <-waitErr:
		t.Fatal(err)
	case result := <-done:
		if result.StatusCode != 0 {
			t.Fatalf("read built files: exit status %d", result.StatusCode)
		}
	}
	logs, err := cli.ContainerLogs(ctx, c.ID, containerpkg.LogsOptions{ShowStdout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	var out bytes.Buffer
	_, err = stdcopy.StdCopy(&out, io.Discard, logs)
	want := "session.upload_progress.name = \"progress\"\nserver {\n    location / {\n        try_files $uri $uri/ =404;\n    }\n}\n"
	if err != nil || out.String() != want {
		t.Errorf("built files: output %q, error %v; want %q", out.String(), err, want)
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
