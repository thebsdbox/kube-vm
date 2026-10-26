package builder

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	containerpkg "github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	controlapi "github.com/moby/buildkit/api/services/control"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

type BuildDiskOptions struct {
	Tag        string
	Dockerfile string
	NoCache    bool
	DiskDir    string
	DiskImage  string
	DiskSize   string
	MountDir   string
	Log        io.Writer
}

func BuildDockerDiskImage(ctx context.Context, opts BuildDiskOptions) (result error) {
	if os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return fmt.Errorf("setuid/setgid execution is not supported")
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if strings.TrimSpace(opts.Tag) == "" {
		return fmt.Errorf("--tag is required")
	}
	if strings.TrimSpace(opts.DiskImage) == "" {
		opts.DiskImage = "kube-vm-disk.img"
	}
	if strings.TrimSpace(opts.DiskDir) == "" {
		opts.DiskDir = "disks"
	}
	if strings.TrimSpace(opts.DiskSize) == "" {
		opts.DiskSize = "2500M"
	}
	if strings.TrimSpace(opts.MountDir) == "" {
		opts.MountDir = "/mnt"
	}
	if strings.TrimSpace(opts.Dockerfile) != "" {
		fmt.Fprintln(opts.Log, "Docker: building image")
		if err := dockerBuildImage(ctx, opts.Tag, opts.Dockerfile, opts.NoCache, opts.Log); err != nil {
			return err
		}
	}
	fmt.Fprintln(opts.Log, "Docker: creating export container")
	containerID, cleanup, err := dockerCreateExportContainer(ctx, opts.Tag)
	if err != nil {
		return err
	}
	defer cleanup()

	diskPath := filepath.Join(opts.DiskDir, opts.DiskImage)
	if err := os.MkdirAll(opts.DiskDir, 0o755); err != nil {
		return fmt.Errorf("create disk directory %q: %w", opts.DiskDir, err)
	}
	if err := createSparseDiskImage(diskPath, opts.DiskSize); err != nil {
		return err
	}
	fmt.Fprintln(opts.Log, "ext4: formatting sparse image")
	if err := runDiskCommand(ctx, opts.Log, "mkfs.ext4", "-F", "-E", "lazy_itable_init=0,lazy_journal_init=0", diskPath); err != nil {
		return err
	}
	fmt.Fprintln(opts.Log, "ext4: mounting image")
	cleanupMount, err := mountDiskImage(diskPath, opts.MountDir)
	if err != nil {
		return err
	}
	defer func() {
		if cleanupMount != nil {
			result = errors.Join(result, cleanupMount())
		}
	}()

	archiveReader, err := dockerExportFilesystem(ctx, containerID)
	if err != nil {
		return err
	}
	defer archiveReader.Close()
	fmt.Fprintln(opts.Log, "ext4: extracting Docker filesystem (numeric ownership and modes)")
	if err := extractTarToDir(archiveReader, opts.MountDir); err != nil {
		return fmt.Errorf("extract exported container image: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintln(opts.Log, "ext4: unmounting and checking filesystem")
	err = cleanupMount()
	cleanupMount = nil
	if err != nil {
		return err
	}
	return runDiskCommand(ctx, opts.Log, "e2fsck", "-fy", diskPath)
}

func newDockerClient() (*client.Client, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	return cli, nil
}

func dockerBuildImage(ctx context.Context, tag, dockerfile string, noCache bool, log io.Writer) error {
	cli, err := newDockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()

	contextReader, err := tarContextForDockerfile(dockerfile)
	if err != nil {
		return err
	}
	resp, err := cli.ImageBuild(ctx, contextReader, types.ImageBuildOptions{
		Tags:       []string{tag},
		Dockerfile: "Dockerfile",
		Remove:     true,
		Version:    types.BuilderBuildKit,
		NoCache:    noCache,
	})
	if err != nil {
		return fmt.Errorf("docker build %s: %w", tag, err)
	}
	defer resp.Body.Close()
	if err := consumeDockerLogs(resp.Body, log); err != nil {
		return fmt.Errorf("docker build %s: %w", tag, err)
	}
	return nil
}

func tarContextForDockerfile(dockerfile string) (io.Reader, error) {
	if strings.TrimSpace(dockerfile) == "" {
		return nil, nil
	}
	ctx := &bytes.Buffer{}
	tw := tar.NewWriter(ctx)
	if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0600, Size: int64(len(dockerfile))}); err != nil {
		return nil, err
	}
	if _, err := tw.Write([]byte(dockerfile)); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return bytes.NewReader(ctx.Bytes()), nil
}

func dockerCreateExportContainer(ctx context.Context, tag string) (string, func(), error) {
	cli, err := newDockerClient()
	if err != nil {
		return "", nil, err
	}
	resp, err := cli.ContainerCreate(ctx, &containerpkg.Config{Image: tag}, nil, nil, nil, "")
	if err != nil {
		cli.Close()
		return "", nil, fmt.Errorf("docker create %s: %w", tag, err)
	}
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = cli.ContainerRemove(cleanupCtx, resp.ID, containerpkg.RemoveOptions{Force: true, RemoveVolumes: true})
		_ = cli.Close()
	}
	return resp.ID, cleanup, nil
}

func dockerExportFilesystem(ctx context.Context, containerID string) (io.ReadCloser, error) {
	cli, err := newDockerClient()
	if err != nil {
		return nil, err
	}
	reader, err := cli.ContainerExport(ctx, containerID)
	if err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("docker export %s: %w", containerID, err)
	}
	return &exportReader{ReadCloser: reader, client: cli}, nil
}

type exportReader struct {
	io.ReadCloser
	client *client.Client
}

func (r *exportReader) Close() error { return errors.Join(r.ReadCloser.Close(), r.client.Close()) }

func createSparseDiskImage(path, size string) error {
	bytesNeeded, err := ParseDiskSize(size)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create disk image %q: %w", path, err)
	}
	defer file.Close()
	if _, err := file.Seek(bytesNeeded-1, io.SeekStart); err != nil {
		return fmt.Errorf("seek disk image %q: %w", path, err)
	}
	if _, err := file.Write([]byte{0}); err != nil {
		return fmt.Errorf("write disk image %q: %w", path, err)
	}
	return nil
}

func ParseDiskSize(size string) (int64, error) {
	size = strings.TrimSpace(strings.ToUpper(size))
	if size == "" {
		return 0, fmt.Errorf("disk size is required")
	}
	multiplier := int64(1)
	switch {
	case strings.HasSuffix(size, "K"):
		multiplier = 1024
		size = strings.TrimSuffix(size, "K")
	case strings.HasSuffix(size, "M"):
		multiplier = 1024 * 1024
		size = strings.TrimSuffix(size, "M")
	case strings.HasSuffix(size, "G"):
		multiplier = 1024 * 1024 * 1024
		size = strings.TrimSuffix(size, "G")
	case strings.HasSuffix(size, "T"):
		multiplier = 1024 * 1024 * 1024 * 1024
		size = strings.TrimSuffix(size, "T")
	}
	value, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse disk size %q: %w", size, err)
	}
	if value <= 0 || value > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("disk size must be positive and not overflow")
	}
	return value * multiplier, nil
}

func mountDiskImage(diskPath, mountDir string) (func() error, error) {
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		return nil, fmt.Errorf("create mount dir %q: %w", mountDir, err)
	}

	diskFile, err := os.OpenFile(diskPath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open disk image %q: %w", diskPath, err)
	}
	defer diskFile.Close()

	ctrl, err := os.OpenFile("/dev/loop-control", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open loop-control: %w", err)
	}
	defer ctrl.Close()

	loopNum, _, errno := unix.Syscall(unix.SYS_IOCTL, ctrl.Fd(), unix.LOOP_CTL_GET_FREE, 0)
	if errno != 0 {
		return nil, fmt.Errorf("loop-control get free: %w", errno)
	}

	loopPath := fmt.Sprintf("/dev/loop%d", loopNum)
	loopFile, err := os.OpenFile(loopPath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open loop device %s: %w", loopPath, err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, loopFile.Fd(), unix.LOOP_SET_FD, diskFile.Fd()); errno != 0 {
		_ = loopFile.Close()
		return nil, fmt.Errorf("attach %q to %s: %w", diskPath, loopPath, errno)
	}
	if err := unix.IoctlLoopSetStatus64(int(loopFile.Fd()), &unix.LoopInfo64{Flags: unix.LO_FLAGS_AUTOCLEAR}); err != nil {
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, loopFile.Fd(), unix.LOOP_CLR_FD, 0)
		_ = loopFile.Close()
		return nil, fmt.Errorf("configure loop autoclear: %w", err)
	}
	if err = unix.Mount(loopPath, mountDir, "ext4", unix.MS_NODEV|unix.MS_NOSUID|unix.MS_NOEXEC, ""); err != nil {
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, loopFile.Fd(), unix.LOOP_CLR_FD, 0)
		_ = loopFile.Close()
		return nil, fmt.Errorf("mount %s on %s: %w", loopPath, mountDir, err)
	}

	cleanup := func() error {
		var firstErr error
		if err := unix.Unmount(mountDir, 0); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
			_ = loopFile.Close()
			return fmt.Errorf("unmount %s: %w", mountDir, err)
		}
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, loopFile.Fd(), unix.LOOP_CLR_FD, 0); errno != 0 && !errors.Is(errno, unix.EINVAL) {
			if firstErr == nil {
				firstErr = fmt.Errorf("detach loop device %s: %w", loopPath, errno)
			}
		}
		_ = loopFile.Close()
		return firstErr
	}
	return cleanup, nil
}

func runDiskCommand(ctx context.Context, log io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Run(); err != nil {
		if correctedFilesystem(name, err) {
			return nil
		}
		return fmt.Errorf("%s %v: %w", name, args, err)
	}

	return nil
}

func correctedFilesystem(name string, err error) bool {
	var exit *exec.ExitError
	return name == "e2fsck" && errors.As(err, &exit) && exit.ExitCode() == 1
}

func consumeDockerLogs(r io.Reader, log io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var message struct {
			ID          string          `json:"id"`
			Aux         json.RawMessage `json:"aux"`
			Stream      string          `json:"stream"`
			Status      string          `json:"status"`
			Progress    string          `json:"progress"`
			Error       string          `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			return err
		}
		if message.Error != "" {
			return errors.New(message.Error)
		}
		if message.ErrorDetail.Message != "" {
			return errors.New(message.ErrorDetail.Message)
		}
		if message.ID == "moby.buildkit.trace" {
			if err := consumeBuildKitTrace(message.Aux, log); err != nil {
				return fmt.Errorf("BuildKit progress: %w", err)
			}
		}
		text := message.Stream
		if text == "" && message.Status != "" {
			text = message.Status + " " + message.Progress + "\n"
		}
		if _, err := io.WriteString(log, text); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func consumeBuildKitTrace(aux json.RawMessage, log io.Writer) error {
	var data []byte
	if err := json.Unmarshal(aux, &data); err != nil {
		return err
	}
	var status controlapi.StatusResponse
	if err := proto.Unmarshal(data, &status); err != nil {
		return err
	}
	for _, vertex := range status.Vertexes {
		state := "RUNNING"
		switch {
		case vertex.GetError() != "":
			state = "ERROR: " + vertex.GetError()
		case vertex.GetCached():
			state = "CACHED"
		case vertex.GetCompleted() != nil:
			state = "DONE"
		case vertex.GetStarted() == nil:
			continue
		}
		if _, err := fmt.Fprintf(log, "%s: %s\n", vertex.GetName(), state); err != nil {
			return err
		}
	}
	for _, progress := range status.Statuses {
		if _, err := fmt.Fprintf(log, "%s: %d/%d\n", progress.GetID(), progress.GetCurrent(), progress.GetTotal()); err != nil {
			return err
		}
	}
	for _, entry := range status.Logs {
		if _, err := log.Write(entry.GetMsg()); err != nil {
			return err
		}
	}
	for _, warning := range status.Warnings {
		if _, err := fmt.Fprintf(log, "WARNING: %s\n", warning.GetShort()); err != nil {
			return err
		}
	}
	return nil
}

func extractTarToDir(r io.Reader, dest string) error {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	type directory struct {
		name   string
		header *tar.Header
	}
	var directories []directory
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		targetPath := filepath.Join(dest, filepath.FromSlash(header.Name))
		if !strings.HasPrefix(filepath.Clean(targetPath), filepath.Clean(dest)+string(os.PathSeparator)) && targetPath != filepath.Clean(dest) {
			return fmt.Errorf("refusing to extract unsafe path %q", header.Name)
		}
		name := filepath.Clean(filepath.FromSlash(header.Name))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
			directories = append(directories, directory{name, header})
		case tar.TypeReg, tar.TypeRegA:
			if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				return err
			}
			out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Chown(header.Uid, header.Gid); err != nil {
				_ = out.Close()
				return err
			}
			// Writing and chown can clear setuid/setgid, so apply modes last.
			if err := out.Chmod(header.FileInfo().Mode()); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				return err
			}
			if err := root.Symlink(header.Linkname, name); err != nil && !os.IsExist(err) {
				return err
			}
			if err := root.Lchown(name, header.Uid, header.Gid); err != nil {
				return err
			}
		case tar.TypeLink:
			if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				return err
			}
			if err := root.Link(filepath.FromSlash(header.Linkname), name); err != nil && !os.IsExist(err) {
				return err
			}
		}
	}
	// Restore directory metadata after children, including pre-existing parents.
	sort.SliceStable(directories, func(i, j int) bool {
		if directories[i].name == "." {
			return false
		}
		if directories[j].name == "." {
			return true
		}
		return strings.Count(directories[i].name, string(os.PathSeparator)) > strings.Count(directories[j].name, string(os.PathSeparator))
	})
	for _, dir := range directories {
		if err := root.Chown(dir.name, dir.header.Uid, dir.header.Gid); err != nil {
			return err
		}
		if err := root.Chmod(dir.name, dir.header.FileInfo().Mode()); err != nil {
			return err
		}
	}
	return nil
}
