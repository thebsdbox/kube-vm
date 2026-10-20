package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"kube-vm/pkg/diskimage"
)

type startProvisionFlags struct {
	files, directories      []string
	fileMode, directoryMode string
	uid, gid                int
}

func (p *startProvisionFlags) register(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringArrayVar(&p.files, "file", nil, "inject a client-local file before boot: HOST=GUEST (repeatable; requires a fresh CoW disk)")
	flags.StringArrayVar(&p.directories, "directory", nil, "create or configure a guest directory before boot (repeatable)")
	flags.StringVar(&p.fileMode, "file-mode", "0600", "octal permissions for injected files")
	flags.StringVar(&p.directoryMode, "directory-mode", "0700", "octal permissions for provisioned directories")
	flags.IntVar(&p.uid, "owner-uid", 0, "guest owner UID for provisioned entries")
	flags.IntVar(&p.gid, "owner-gid", 0, "guest owner GID for provisioned entries")
}

func (p *startProvisionFlags) entries(snapshot, base string, blocks []string) ([]diskimage.RequestEntry, error) {
	count := len(p.files) + len(p.directories)
	if count == 0 {
		return nil, nil
	}
	if snapshot != "" {
		return nil, fmt.Errorf("file provisioning cannot be combined with --snapshot")
	}
	if count > diskimage.MaxProvisionEntries {
		return nil, fmt.Errorf("provision supports at most %d entries", diskimage.MaxProvisionEntries)
	}
	if strings.TrimSpace(base) == "" && len(blocks) == 0 {
		return nil, fmt.Errorf("file provisioning requires --base-disk or a fresh --cow-block")
	}
	if _, err := parseProvisionMode("--file-mode", p.fileMode); err != nil {
		return nil, err
	}
	if _, err := parseProvisionMode("--directory-mode", p.directoryMode); err != nil {
		return nil, err
	}
	entries := make([]diskimage.RequestEntry, 0, count)
	for _, guest := range p.directories {
		entries = append(entries, diskimage.RequestEntry{
			Path: guest, Mode: p.directoryMode, UID: p.uid, GID: p.gid, Directory: true,
		})
	}
	remaining := int64(diskimage.MaxProvisionBytes)
	for _, mapping := range p.files {
		host, guest, ok := strings.Cut(mapping, "=")
		if !ok || host == "" || guest == "" {
			return nil, fmt.Errorf("--file requires HOST=GUEST with nonempty paths")
		}
		info, err := os.Lstat(host)
		if err != nil {
			return nil, fmt.Errorf("inspect --file source: %w", err)
		}
		if info.Size() > remaining {
			return nil, fmt.Errorf("provision file contents exceed %d bytes", diskimage.MaxProvisionBytes)
		}
		data, err := readProvisionSourceLimit(host, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(data))
		if remaining < 0 {
			return nil, fmt.Errorf("provision file contents exceed %d bytes", diskimage.MaxProvisionBytes)
		}
		entries = append(entries, diskimage.RequestEntry{
			Path: guest, Data: data, Mode: p.fileMode, UID: p.uid, GID: p.gid,
		})
	}
	if _, err := diskimage.ParseEntries(entries); err != nil {
		return nil, err
	}
	return entries, nil
}
