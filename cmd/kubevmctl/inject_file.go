package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"kube-vm/vmconfig"
)

const maxInjectedFile = 1 << 20

func newInjectFileCmd() *cobra.Command {
	var source, modeText string
	var guestUID, guestGID uint32
	cmd := &cobra.Command{
		Use:   "inject-file <guest-path>",
		Short: "Bind mount a read-only, memory-only file in a running VM",
		Long: "Inject up to 1 MiB over vsock without writing the contents to the guest disk.\n" +
			"Requires guest swap disabled and enough host memory-lock allowance to pin the VM RAM.\n" +
			"Host swap may remain enabled. Permanently disables disk-backed\n" +
			"pause and snapshots for this VM, including if a later injection step fails.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := args[0]
			if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path || len(path) > 4096 || strings.ContainsAny(path, "\x00\n\r") {
				return fmt.Errorf("guest path must be a clean absolute file path of at most 4096 bytes")
			}
			mode, err := strconv.ParseUint(modeText, 8, 32)
			if err != nil || mode == 0 || mode&^0o444 != 0 {
				return fmt.Errorf("--mode must be a nonzero read-only octal mode (for example 0400 or 0440)")
			}
			if source == "" {
				return fmt.Errorf("--source is required (use - for stdin)")
			}
			if guestUID == ^uint32(0) || guestGID == ^uint32(0) {
				return fmt.Errorf("guest UID and GID must be less than 4294967295")
			}
			target, err := resolveVMUID(socketPath, uid)
			if err != nil {
				return err
			}
			backend := vmconfig.VSockSocketPath(socketPath, target)
			if info, err := os.Stat(backend); err != nil {
				return fmt.Errorf("VM has no vsock bridge; start it with --vsock: %w", err)
			} else if info.Mode()&os.ModeSocket == 0 {
				return fmt.Errorf("VM vsock bridge is not a socket")
			}
			resp, err := controlDial(socketPath, "protect-memory", map[string]any{"uid": target})
			if err != nil {
				return err
			}
			if !resp.OK {
				return fmt.Errorf("protect VM memory: %s", resp.Error)
			}
			if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
				return fmt.Errorf("disable CLI core dumps: %w", err)
			}
			input := cmd.InOrStdin()
			if source != "-" {
				f, err := os.Open(source)
				if err != nil {
					return err
				}
				defer f.Close()
				input = f
			}
			sourceBuffer := make([]byte, maxInjectedFile+1)
			if err := unix.Mlock(sourceBuffer); err != nil {
				_ = unix.Munlock(sourceBuffer)
				return fmt.Errorf("lock source buffer against host swap: %w", err)
			}
			defer func() {
				clear(sourceBuffer)
				_ = unix.Munlock(sourceBuffer)
			}()
			n, err := io.ReadFull(input, sourceBuffer)
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return fmt.Errorf("read source: %w", err)
			}
			data := sourceBuffer[:n]
			if len(data) > maxInjectedFile {
				return fmt.Errorf("source exceeds 1 MiB")
			}
			if err := injectFile(backend, path, data, uint32(mode), guestUID, guestGID); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Memory-only file mounted at %s\n", path)
			return nil
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "source file, or - for stdin (avoid secret values in command arguments)")
	cmd.Flags().StringVar(&modeText, "mode", "0400", "read-only guest file mode in octal")
	cmd.Flags().Uint32Var(&guestUID, "guest-uid", 0, "numeric guest file owner UID")
	cmd.Flags().Uint32Var(&guestGID, "guest-gid", 0, "numeric guest file owner GID")
	return cmd
}

func injectFile(backend, path string, data []byte, mode, owner, group uint32) error {
	conn, err := net.DialTimeout("unix", backend, 10*time.Second)
	if err != nil {
		return fmt.Errorf("connect VM vsock bridge: %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	// Zero is outside the legacy socket-path length range.
	header := make([]byte, 28)
	copy(header[2:], "KVMFILE1")
	binary.LittleEndian.PutUint16(header[10:], uint16(len(path)))
	binary.LittleEndian.PutUint32(header[12:], uint32(len(data)))
	binary.LittleEndian.PutUint32(header[16:], mode)
	binary.LittleEndian.PutUint32(header[20:], owner)
	binary.LittleEndian.PutUint32(header[24:], group)
	if _, err := io.Copy(conn, strings.NewReader(string(header)+path)); err != nil {
		return fmt.Errorf("send injection header: %w", err)
	}
	if err := readVSockStatus(conn); err != nil {
		return fmt.Errorf("guest rejected injection (requires memory-file support in kube-vm-init): %w", err)
	}
	if _, err := io.Copy(conn, bytes.NewReader(data)); err != nil {
		return fmt.Errorf("send file contents: %w", err)
	}
	if err := readVSockStatus(conn); err != nil {
		return fmt.Errorf("mount guest file: %w", err)
	}
	return nil
}
