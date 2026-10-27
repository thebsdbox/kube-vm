package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

func newSwitchRegisterCmd() *cobra.Command {
	var mac string
	cmd := &cobra.Command{
		Use:   "switch-register <uid>",
		Short: "Register a running TAP VM with kube-vm-switch",
		Long:  "Register a VM's TAP and guest Ethernet MAC with the configured kube-vm-switch socket. The guest MAC must be configured inside the guest; the host TAP MAC is not the guest MAC.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(mac) == "" {
				return fmt.Errorf("--mac is required (use the guest Ethernet MAC)")
			}
			resp, err := dialVM(socketPath, "switch-register", map[string]any{"uid": args[0], "mac": mac})
			if err != nil {
				return err
			}
			if !resp.OK {
				return fmt.Errorf("switch registration failed: %s", resp.Error)
			}
			if resp.Port == nil {
				return fmt.Errorf("switch registration returned no port")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "id=%s interface=%s mac=%s ifindex=%d\n", resp.Port.ID, resp.Port.Interface, resp.Port.MAC, resp.Port.IfIndex)
			return nil
		},
	}
	cmd.Flags().StringVar(&mac, "mac", "", "guest Ethernet MAC address (not the host TAP MAC)")
	return cmd
}
