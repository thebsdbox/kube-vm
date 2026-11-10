package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

func newDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "delete [uid]...",
		Aliases: []string{"remove", "rm"},
		Short:   "Delete stopped VMs and their managed CoW overlays sequentially",
		Long: "Delete one or more fully stopped VMs and their managed CoW overlays. " +
			"Base images, external disks, snapshots and templates are preserved. " +
			"Each target is attempted in order; failures do not skip remaining targets.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			targets := append([]string(nil), args...)
			if uid != "" {
				targets = append([]string{uid}, targets...)
			}
			if len(targets) == 0 {
				return fmt.Errorf("at least one uid is required")
			}
			// Resolve every prefix before any deletion so a prior removal cannot
			// make an initially ambiguous destructive target become unambiguous.
			resolved := make([]string, len(targets))
			var failures []error
			for i, target := range targets {
				var err error
				resolved[i], err = resolveVMUID(socketPath, strings.TrimSpace(target))
				if err != nil {
					failures = append(failures, fmt.Errorf("delete %q: %w", target, err))
				}
			}
			seen := make(map[string]bool)
			for _, target := range resolved {
				if target == "" || seen[target] {
					continue
				}
				seen[target] = true
				resp, err := controlDial(socketPath, "delete", map[string]any{"uid": target})
				if err == nil && !resp.OK {
					message := resp.Error
					if message == "" {
						message = "control request failed"
					}
					err = errors.New(message)
				}
				if err != nil {
					failures = append(failures, fmt.Errorf("delete %q: %w", target, err))
					continue
				}
				fmt.Fprintf(cmd.OutOrStdout(), "deleted uid=%s\n", target)
			}
			return errors.Join(failures...)
		},
	}
}
