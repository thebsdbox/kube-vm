package main

import (
	"kube-vm/control"

	"github.com/spf13/cobra"
)

var memoryBalancing bool
var memoryMinMiB int

func registerMemoryFlags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&memoryBalancing, "memory-balancing", false, "opt in to automatic virtio balloon memory redistribution")
	cmd.Flags().IntVar(&memoryMinMiB, "memory-min", 0, "minimum guest memory in MiB (requires --memory-balancing; default half of --mem)")
}

func addMemoryPayload(cmd *cobra.Command, payload map[string]any) error {
	if memoryBalancing || cmd.Flags().Changed("memory-balancing") {
		payload["memory_balancing"] = memoryBalancing
	}
	if cmd.Flags().Changed("memory-balancing") && !memoryBalancing && !cmd.Flags().Changed("memory-min") && memoryMinMiB == 0 {
		delete(payload, "memory_min")
	}
	if memoryMinMiB != 0 || cmd.Flags().Changed("memory-min") {
		payload["memory_min"] = memoryMinMiB
	}
	_, _, err := control.ParseMemoryOptions(payload)
	return err
}
