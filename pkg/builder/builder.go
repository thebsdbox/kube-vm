package builder

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types"
	containerpkg "github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"golang.org/x/sys/unix"
	"kube-vm/pkg/imageauth"
)

type BuildDiskOptions struct {
	Tag        string
	Dockerfile string
	DiskDir    string
	DiskImage  string
	DiskSize   string
	MountDir   string
	SigningKey string
}

func BuildDockerDiskImage(ctx context.Context, opts BuildDiskOptions) error {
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
		if err := dockerBuildImage(ctx, opts.Tag, opts.Dockerfile); err != nil {
			return err
		}
	}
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
	if err := formatDiskImage(diskPath); err != nil {
		return err
	}
	cleanupMount, err := mountDiskImage(diskPath, opts.MountDir)
	if err != nil {
		return err
	}
	defer func() {
		if cleanupMount != nil {
			_ = cleanupMount()
		}
	}()

	archiveReader, err := dockerExportFilesystem(ctx, containerID)
	if err != nil {
		return err
	}
	defer archiveReader.Close()
	if err := extractTarToDir(archiveReader, opts.MountDir); err != nil {
		return fmt.Errorf("extract exported container image: %w", err)
	}
	unmount := cleanupMount
	cleanupMount = nil
	return finalizeDiskImage(diskPath, unmount, opts.SigningKey)
}

func finalizeDiskImage(diskPath string, unmount func() error, signingKey string) error {
	if err := unmount(); err != nil {
		return fmt.Errorf("unmount before image finalization: %w", err)
	}
	if err := e2fsckDiskImage(diskPath); err != nil {
		return err
	}
	if signingKey != "" {
		return imageauth.Sign(diskPath, signingKey)
	}
	return nil
}

func newDockerClient() (*client.Client, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	return cli, nil
}

func dockerBuildImage(ctx context.Context, tag, dockerfile string) error {
	cli, err := newDockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()

	contextReader, err := tarContextForDockerfile(dockerfile)
	if err != nil {
		return err
	}
	buildOpts := types.ImageBuildOptions{
		Tags:       []string{tag},
		Dockerfile: filepath.ToSlash(dockerfile),
		Remove:     true,
	}
	resp, err := cli.ImageBuild(ctx, contextReader, buildOpts)
	if err != nil {
		return fmt.Errorf("docker build %s: %w", tag, err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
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
	if err := archiveDirToTar(tw, ".", filepath.Clean(dockerfile)); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return bytes.NewReader(ctx.Bytes()), nil
}

func archiveDirToTar(tw *tar.Writer, rootDir, dockerfile string) error {
	return filepath.Walk(rootDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relPath, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		if relPath == "." {
			relPath = ""
		}
		if relPath == dockerfile {
			relPath = filepath.Base(dockerfile)
		}
		if relPath == "" {
			return nil
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(relPath)
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(tw, file)
		return err
	})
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
		_ = cli.ContainerRemove(context.Background(), resp.ID, types.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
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
	return reader, nil
}

func createSparseDiskImage(path, size string) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create disk image %q: %w", path, err)
	}
	defer file.Close()
	bytesNeeded, err := parseDiskSize(size)
	if err != nil {
		return err
	}
	if _, err := file.Seek(bytesNeeded-1, io.SeekStart); err != nil {
		return fmt.Errorf("seek disk image %q: %w", path, err)
	}
	if _, err := file.Write([]byte{0}); err != nil {
		return fmt.Errorf("write disk image %q: %w", path, err)
	}
	return nil
}

func parseDiskSize(size string) (int64, error) {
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
	if value <= 0 {
		return 0, fmt.Errorf("disk size must be positive")
	}
	return value * multiplier, nil
}

func formatDiskImage(path string) error {
	return runDiskCommand("mkfs.ext4", "-F", "-E", "lazy_itable_init=0,lazy_journal_init=0", path)
}

func mountDiskImage(diskPath, mountDir string) (func() error, error) {
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		return nil, fmt.Errorf("create mount dir %q: %w", mountDir, err)
	}

	diskFile, err := os.OpenFile(diskPath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open disk image %q: %w", diskPath, err)
	}
	defer func() {
		if err != nil {
			_ = diskFile.Close()
		}
	}()

	ctrl, err := os.OpenFile("/dev/loop-control", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open loop-control: %w", err)
	}
	defer func() {
		if err != nil {
			_ = ctrl.Close()
		}
	}()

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
	if err = unix.Mount(loopPath, mountDir, "ext4", 0, ""); err != nil {
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, loopFile.Fd(), unix.LOOP_CLR_FD, 0)
		_ = loopFile.Close()
		return nil, fmt.Errorf("mount %s on %s: %w", loopPath, mountDir, err)
	}

	cleanup := func() error {
		var firstErr error
		if err := unix.Unmount(mountDir, 0); err != nil {
			firstErr = fmt.Errorf("unmount %s: %w", mountDir, err)
		}
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, loopFile.Fd(), unix.LOOP_CLR_FD, 0); errno != 0 && !errors.Is(errno, unix.EINVAL) {
			if firstErr == nil {
				firstErr = fmt.Errorf("detach loop device %s: %w", loopPath, errno)
			}
		}
		_ = loopFile.Close()
		_ = diskFile.Close()
		_ = ctrl.Close()
		return firstErr
	}
	return cleanup, nil
}

func unmountDiskImage(mountDir string) error {
	return unix.Unmount(mountDir, 0)
}

func e2fsckDiskImage(path string) error {
	err := runDiskCommand("e2fsck", "-fy", path)
	var exit *exec.ExitError
	// e2fsck's status is a bitmask: 1 means errors were corrected.
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	return err
}

func runDiskCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if os.Geteuid() != 0 {
		cmd = exec.Command("sudo", append([]string{name}, args...)...)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w", name, args, err)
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
