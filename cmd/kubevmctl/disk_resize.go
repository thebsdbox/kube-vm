package main

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"kube-vm/vmconfig"
)

func newDiskResizeCmd() *cobra.Command {
	var size string
	var diskIndex int
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "resize [uid] --size SIZE",
		Short: "Grow a VM's copy-on-write disk",
		Long: "Grow a daemon-managed VM's writable copy-on-write disk beyond its base image. " +
			"Running VMs grow live and the guest kernel sees the new capacity immediately; stopped VMs see it on their next start. " +
			"Paused VMs must be resumed first. Disks can only grow. " +
			"Sizes accept bytes or K, M, G, T, P suffixes (powers of 1024; 10G = 10GiB) and must be multiples of 512 bytes. " +
			"Grow the guest filesystem afterwards, for example with `resize2fs /dev/vda` inside the guest. " +
			"Grown overlays use CoW format version 2, which older kube-vm releases cannot open.",
		Example: "  kubevmctl disk resize vm1 --size 10G\n" +
			"  kubevmctl disk resize --uid vm1 --disk 1 --size 20GiB",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			if uid == "" {
				return fmt.Errorf("provide a VM uid")
			}
			bytes, err := vmconfig.ParseDiskSize(size)
			if err != nil {
				return fmt.Errorf("--size: %w", err)
			}
			payload := map[string]any{"uid": uid, "size": bytes}
			if cmd.Flags().Changed("disk") {
				if diskIndex < 0 {
					return fmt.Errorf("--disk must be a nonnegative block index")
				}
				payload["disk"] = diskIndex
			}
			resp, err := dialVM(socketPath, "disk-resize", payload)
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			if resp.DiskResize == nil {
				return fmt.Errorf("daemon did not report the resized disk; upgrade kube-vm")
			}
			result := resp.DiskResize
			if jsonOutput {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(result)
			}
			when := "on its next start"
			if result.Live {
				when = "now"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "uid=%s disk=%d size=%d bytes (was %d)\nThe guest sees the new capacity %s; grow its filesystem inside the guest, e.g. resize2fs /dev/vda\n",
				result.UID, result.Disk, result.SizeBytes, result.PreviousBytes, when)
			return err
		},
	}
	cmd.Flags().StringVar(&size, "size", "", "new guest-visible disk size, e.g. 10G (required)")
	cmd.Flags().IntVar(&diskIndex, "disk", -1, "zero-based block index (required if the VM has multiple CoW disks)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "print the result as JSON")
	_ = cmd.MarkFlagRequired("size")
	return cmd
}
