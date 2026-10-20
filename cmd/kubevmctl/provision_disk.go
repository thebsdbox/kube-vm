package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"kube-vm/pkg/diskimage"
)

var provisionDisk = diskimage.Provision

func newProvisionDiskCmd() *cobra.Command {
	var base, overlay, fileModeText, directoryModeText string
	var files, directories []string
	var ownerUID, ownerGID int
	cmd := &cobra.Command{
		Use:   "provision-disk",
		Short: "Provision files into a new offline ext4 copy-on-write overlay",
		Long: "Create a new plaintext overlay from a trusted, clean, unmounted raw ext4 base.\n" +
			"This local command does not contact the daemon. Never edit a live disk.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(base) == "" || strings.TrimSpace(overlay) == "" {
				return fmt.Errorf("--base and --overlay must not be empty")
			}
			if len(files)+len(directories) == 0 {
				return fmt.Errorf("at least one --file or --directory is required")
			}
			if ownerUID < 0 || ownerGID < 0 || uint64(ownerUID) > uint64(^uint32(0)) || uint64(ownerGID) > uint64(^uint32(0)) {
				return fmt.Errorf("--owner-uid and --owner-gid must be unsigned 32-bit integers")
			}
			fileMode, err := parseProvisionMode("--file-mode", fileModeText)
			if err != nil {
				return err
			}
			directoryMode, err := parseProvisionMode("--directory-mode", directoryModeText)
			if err != nil {
				return err
			}
			entries := make([]diskimage.Entry, 0, len(directories)+len(files))
			for _, path := range directories {
				entries = append(entries, diskimage.Entry{
					Path: path, Directory: true, Mode: directoryMode, UID: ownerUID, GID: ownerGID,
				})
			}
			for _, mapping := range files {
				host, guest, ok := strings.Cut(mapping, "=")
				if !ok || host == "" || guest == "" {
					return fmt.Errorf("--file requires HOST=GUEST with nonempty paths")
				}
				data, err := readProvisionSource(host)
				if err != nil {
					return err
				}
				entries = append(entries, diskimage.Entry{
					Path: guest, Data: data, Mode: fileMode, UID: ownerUID, GID: ownerGID,
				})
			}
			if err := provisionDisk(base, overlay, entries); err != nil {
				return fmt.Errorf("provision disk: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), overlay)
			return err
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&base, "base", "", "local read-only raw ext4 base image (required)")
	flags.StringVar(&overlay, "overlay", "", "new overlay path; must not already exist (required)")
	flags.StringArrayVar(&files, "file", nil, "copy a regular local file: HOST=GUEST (repeatable)")
	flags.StringArrayVar(&directories, "directory", nil, "create or set permissions on a guest directory (repeatable)")
	flags.IntVar(&ownerUID, "owner-uid", 0, "guest owner UID for provisioned entries")
	flags.IntVar(&ownerGID, "owner-gid", 0, "guest owner GID for provisioned entries")
	flags.StringVar(&fileModeText, "file-mode", "0600", "octal guest file permissions")
	flags.StringVar(&directoryModeText, "directory-mode", "0700", "octal guest directory permissions")
	_ = cmd.MarkFlagRequired("base")
	_ = cmd.MarkFlagRequired("overlay")
	return cmd
}

func parseProvisionMode(flag, text string) (os.FileMode, error) {
	mode, err := strconv.ParseUint(strings.TrimPrefix(text, "0o"), 8, 32)
	if err != nil || mode > 0777 {
		return 0, fmt.Errorf("%s must be octal permissions between 0000 and 0777", flag)
	}
	return os.FileMode(mode), nil
}

func readProvisionSource(path string) ([]byte, error) {
	return readProvisionSourceLimit(path, -1)
}

func readProvisionSourceLimit(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect --file source %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("--file source %q must be a regular file, not a symlink or device", path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve --file source %q: %w", path, err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve --file source %q: %w", path, err)
	}
	if resolved != absolute {
		return nil, fmt.Errorf("--file source %q must not traverse symlinks", path)
	}
	source, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read --file source %q: %w", path, err)
	}
	defer source.Close()
	openedInfo, err := source.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, fmt.Errorf("--file source %q changed while opening", path)
	}
	var reader io.Reader = source
	if limit >= 0 {
		reader = io.LimitReader(source, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read --file source %q: %w", path, err)
	}
	if limit >= 0 && int64(len(data)) > limit {
		return nil, fmt.Errorf("provision file contents exceed the start request limit")
	}
	return data, nil
}
