package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

func newMemoryKeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "memory-key", Short: "Manage daemon memory-encryption keys (never exports key material)",
		Long: "Manage daemon memory-encryption keys. Configure the daemon with --memory-key-dir. " +
			"Back up the secure key directory externally and retain all old keys for restore. " +
			"Generating a key activates only the first key; use activate to rotate. " +
			"Import reads a private local file containing exactly 32 raw AES key bytes, not a key argument. " +
			"Keys cannot be exported, deleted, or disabled through this CLI.",
	}
	for _, spec := range []struct {
		use, short, operation string
		args                  cobra.PositionalArgs
	}{
		{"list", "Show key IDs and active key", "status", cobra.NoArgs},
		{"generate", "Generate a key; only the first key is activated automatically", "generate", cobra.NoArgs},
		{"import PATH", "Import exactly 32 raw bytes from a private regular non-symlink file", "import", cobra.ExactArgs(1)},
		{"activate ID", "Activate a retained key by ID", "activate", cobra.ExactArgs(1)},
	} {
		cmd.AddCommand(&cobra.Command{
			Use: spec.use, Short: spec.short, Args: spec.args,
			RunE: func(cmd *cobra.Command, args []string) error {
				payload := map[string]any{"operation": spec.operation}
				switch spec.operation {
				case "import":
					key, err := readMemoryKeyFile(args[0])
					if err != nil {
						return err
					}
					payload["key"] = base64.StdEncoding.EncodeToString(key)
					clear(key)
					defer delete(payload, "key")
				case "activate":
					if strings.TrimSpace(args[0]) == "" {
						return fmt.Errorf("key ID must not be empty")
					}
					payload["id"] = args[0]
				}
				resp, err := controlDial(socketPath, "memory-keys", payload)
				if err != nil {
					return fmt.Errorf("memory keys: %w", err)
				}
				if !resp.OK {
					return fmt.Errorf("memory keys: %s", resp.Error)
				}
				if resp.MemoryKeys == nil {
					return fmt.Errorf("daemon returned no memory-key status; upgrade kube-vm")
				}
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(resp.MemoryKeys)
			},
		})
	}
	return cmd
}

func readMemoryKeyFile(path string) ([]byte, error) {
	// Nonblocking avoids hanging on FIFOs; NOFOLLOW rejects final-component symlinks,
	// including replacement races. Inspect the opened descriptor, not just its path.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open private key file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat private key file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("key file must be regular, non-symlink, and private (no group/other permissions)")
	}
	if info.Size() != 32 {
		return nil, fmt.Errorf("key file must contain exactly 32 raw bytes")
	}
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, fmt.Errorf("key file must contain exactly 32 readable raw bytes")
	}
	return key, nil
}
