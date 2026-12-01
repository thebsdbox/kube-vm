package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"kube-vm/pkg/guestlog"

	"github.com/spf13/cobra"
)

func newInitLogsCmd() *cobra.Command {
	var jsonOutput, follow bool
	var interval time.Duration
	cmd := &cobra.Command{
		Use:   "init-logs [uid]",
		Short: "Show errors kube-vm-init reported over vsock",
		Long: "Show log records that kube-vm-init sent from inside the guest to the host over " +
			"virtio-vsock (ginit.log_port, default 1025). The daemon keeps the most recent " +
			strconv.Itoa(guestlog.DefaultLimit) + " records per VM, including after the VM stops.",
		Example: strings.TrimSpace(`
  kubevmctl init-logs vm-123
  kubevmctl init-logs vm-123 --follow
  kubevmctl init-logs vm-123 --json`),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := uid
			if len(args) > 0 {
				target = args[0]
			}
			target = strings.TrimSpace(target)
			if target == "" {
				return fmt.Errorf("uid is required")
			}
			if interval <= 0 {
				return fmt.Errorf("--interval must be positive")
			}
			resolved, err := resolveVMUID(socketPath, target)
			if err != nil {
				return err
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			return runInitLogs(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), resolved, jsonOutput, follow, interval)
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit the snapshot as JSON (one record per line with --follow)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new records until interrupted")
	cmd.Flags().DurationVar(&interval, "interval", time.Second, "poll interval for --follow")
	return cmd
}

func fetchInitLogs(target string, after uint64) (guestlog.Snapshot, error) {
	resp, err := controlDial(socketPath, "init-logs", map[string]any{"uid": target, "after": after})
	if err != nil {
		return guestlog.Snapshot{}, err
	}
	if !resp.OK {
		if resp.Error != "" {
			return guestlog.Snapshot{}, errors.New(resp.Error)
		}
		return guestlog.Snapshot{}, errors.New("control request failed")
	}
	if resp.InitLogs == nil {
		return guestlog.Snapshot{}, errors.New("control request returned no init logs")
	}
	return *resp.InitLogs, nil
}

func runInitLogs(ctx context.Context, out, errOut io.Writer, target string, jsonOutput, follow bool, interval time.Duration) error {
	var after uint64
	var started time.Time
	for first := true; ; first = false {
		logs, err := fetchInitLogs(target, after)
		if err != nil {
			return err
		}
		if !first && !logs.Started.Equal(started) {
			// The UID was started again; the cursor belongs to the earlier boot.
			fmt.Fprintf(errOut, "-- uid=%s restarted; showing records from the new boot --\n", target)
			if logs, err = fetchInitLogs(target, 0); err != nil {
				return err
			}
		}
		started = logs.Started
		if first && !logs.Enabled {
			if jsonOutput && !follow {
				return writeInitLogsJSON(out, logs)
			}
			fmt.Fprintf(errOut, "guest init logs are not enabled for uid=%s; start it with a guest vsock proxy port (kubevmctl start --vsock PORT)\n", target)
			return nil
		}
		if first && logs.Dropped > 0 && !jsonOutput {
			fmt.Fprintf(errOut, "-- %d older records were discarded --\n", logs.Dropped)
		}
		if jsonOutput && !follow {
			return writeInitLogsJSON(out, logs)
		}
		for _, entry := range logs.Entries {
			if jsonOutput {
				if err := json.NewEncoder(out).Encode(entry); err != nil {
					return err
				}
				continue
			}
			if _, err := io.WriteString(out, formatInitLogEntry(entry)); err != nil {
				return err
			}
		}
		if first && !follow && len(logs.Entries) == 0 && !jsonOutput {
			fmt.Fprintf(errOut, "no guest init records for uid=%s\n", target)
		}
		if !follow {
			return nil
		}
		after = logs.Next
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func writeInitLogsJSON(out io.Writer, logs guestlog.Snapshot) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(logs)
}

// formatInitLogEntry renders "TIME LEVEL MSG key=value..." with continuation
// lines of multi-line messages indented.
func formatInitLogEntry(entry guestlog.Entry) string {
	when := entry.Time
	if when == "" {
		when = entry.Received.UTC().Format(time.RFC3339Nano)
	}
	var b strings.Builder
	b.WriteString(terminalText(when))
	b.WriteByte(' ')
	b.WriteString(terminalText(entry.Level))
	b.WriteByte(' ')
	b.WriteString(strings.ReplaceAll(strings.TrimRight(terminalText(entry.Message), "\n"), "\n", "\n    "))
	keys := make([]string, 0, len(entry.Attrs))
	for key := range entry.Attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		b.WriteByte(' ')
		b.WriteString(attrText(key))
		b.WriteByte('=')
		b.WriteString(attrText(entry.Attrs[key]))
	}
	if entry.Truncated {
		b.WriteString(" (truncated)")
	}
	b.WriteByte('\n')
	return b.String()
}

func attrText(s string) string {
	if s == "" || strings.IndexFunc(s, func(r rune) bool { return r == '"' || r == '=' || unicode.IsSpace(r) || !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(s)
	}
	return s
}

// terminalText keeps guest-supplied text from driving the terminal even if a
// daemon did not sanitize it.
func terminalText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (!unicode.IsControl(r) && !unicode.Is(unicode.Bidi_Control, r)) {
			return r
		}
		return unicode.ReplacementChar
	}, s)
}
