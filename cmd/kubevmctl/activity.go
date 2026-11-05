package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"kube-vm/control"
)

func activityPayload() map[string]any {
	return map[string]any{"activity_timeout": activityTimeout,
		"activity_disk_timeout": activityDiskTimeout, "wake_on_network": activityWakeOnNetwork}
}

func registerActivityFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&activityDiskTimeout, "activity-disk-timeout", "0", "total idle duration before spilling RAM to disk (must exceed --activity-timeout; 0 disables)")
	cmd.Flags().BoolVar(&activityWakeOnNetwork, "wake-on-network", true, "resume automatically paused VMs on incoming NIC traffic")
}

func newActivityTimeoutCmd() *cobra.Command {
	var timeout string
	var diskTimeout string
	var wake bool
	cmd := &cobra.Command{
		Use:   "activity-timeout [uid]",
		Short: "Set a VM's automatic idle-pause timeout",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			payload := map[string]any{"uid": uid, "activity_timeout": timeout,
				"activity_disk_timeout": diskTimeout, "wake_on_network": wake}
			if _, err := control.ParseActivityOptions(payload); err != nil {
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
			fmt.Fprintf(cmd.OutOrStdout(), "activity_disk_timeout=%s\nwake_on_network=%t\n", diskTimeout, wake)
			return nil
		},
	}
	cmd.Flags().StringVar(&timeout, "timeout", "", "idle duration before pausing (e.g. 5m; 0 disables)")
	cmd.Flags().StringVar(&diskTimeout, "disk-timeout", "0", "total idle duration before spilling RAM to disk (must exceed --timeout; 0 disables)")
	cmd.Flags().BoolVar(&wake, "wake-on-network", true, "resume automatically on incoming NIC traffic")
	_ = cmd.MarkFlagRequired("timeout")
	return cmd
}
