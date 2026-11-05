package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"kube-vm/control"
)

func newActivityTimeoutCmd() *cobra.Command {
	var timeout string
	cmd := &cobra.Command{
		Use:   "activity-timeout [uid]",
		Short: "Set a VM's automatic idle-pause timeout",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			payload := map[string]any{"uid": uid, "activity_timeout": timeout}
			if _, err := control.ParseActivityTimeout(payload); err != nil {
				return err
			}
			resp, err := dialVM(socketPath, "activity-timeout", payload)
			if err != nil {
				return err
			}
			if !resp.OK {
				return fmt.Errorf("set activity timeout: %s", resp.Error)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "uid=%s\nactivity_timeout=%s\n", resp.UID, timeout)
			return nil
		},
	}
	cmd.Flags().StringVar(&timeout, "timeout", "", "idle duration before pausing (e.g. 5m; 0 disables)")
	_ = cmd.MarkFlagRequired("timeout")
	return cmd
}
