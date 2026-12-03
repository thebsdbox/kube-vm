package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"kube-vm/pkg/diskimage"
)

func newDiskCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "disk", Short: "Inspect CoW disk evidence or grow VM disks"}
	cmd.AddCommand(newDiskInspectCmd())
	cmd.AddCommand(newDiskResizeCmd())
	return cmd
}

func newDiskInspectCmd() *cobra.Command {
	var base, overlay string
	var jsonOutput bool
	var diskIndex int
	options := diskimage.InspectOptions{}
	cmd := &cobra.Command{
		Use:   "inspect (--uid <vm> | --base <base.img> --overlay <vm.overlay>)",
		Short: "Compare a CoW disk with its original base and report file changes",
		Long: "Read stable offline copies of a kube-vm CoW overlay and its exact original base. " +
			"Reports retained block history and raw ext4 file changes, metadata and content hashes. " +
			"Does not mount images, replay journals, recover deleted content or follow guest symlinks. " +
			"For other filesystems use --blocks-only. Inputs must be trusted; the filesystem parser is not a sandbox. " +
			"Use --uid to discover paths from a paused or stopped daemon-managed VM (unique prefixes work). " +
			"If it has multiple CoW disks, select a zero-based block index with --disk. " +
			"Stop the VM or use coherent copies before inspecting; do not copy an actively written overlay. " +
			"UID discovery does not pause, lock or snapshot the VM; keep it stopped or paused throughout inspection.",
		Example: "  kubevmctl disk inspect --base base.img --overlay vm.overlay\n" +
			"  kubevmctl disk inspect --uid vm1\n" +
			"  kubevmctl disk inspect --uid vm1 --disk 1 --json --blocks\n" +
			"  kubevmctl disk inspect --base base.img --overlay vm.overlay --json --blocks\n" +
			"  kubevmctl disk inspect --base base.img --overlay vm.overlay --blocks-only",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// --uid is inherited from the root command. Standalone local
			// command tests intentionally have no daemon flags.
			var targetUID string
			if cmd.Flags().Lookup("uid") != nil {
				var err error
				targetUID, err = cmd.Flags().GetString("uid")
				if err != nil {
					return err
				}
			}
			if targetUID != "" && (cmd.Flags().Changed("base") || cmd.Flags().Changed("overlay")) {
				return fmt.Errorf("--uid cannot be combined with --base or --overlay; use explicit paths for offline copies")
			}
			if targetUID == "" && (base == "" || overlay == "") {
				return fmt.Errorf("provide --uid or both --base and --overlay")
			}
			if cmd.Flags().Changed("disk") && (targetUID == "" || diskIndex < 0) {
				return fmt.Errorf("--disk requires --uid and a nonnegative block index")
			}
			if options.MaxFiles <= 0 {
				return fmt.Errorf("--max-files must be positive")
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			inspectionBase, inspectionOverlay := base, overlay
			var target *inspectionVMTarget
			if targetUID != "" {
				var err error
				target, err = resolveInspectionVM(socketPath, targetUID, diskIndex)
				if err != nil {
					return err
				}
				inspectionBase, inspectionOverlay = target.Base, target.Overlay
			}
			report, err := diskimage.Inspect(ctx, inspectionBase, inspectionOverlay, options)
			if err != nil {
				return err
			}
			if target != nil {
				if err := verifyInspectionVM(socketPath, target); err != nil {
					return err
				}
				report.Warnings = append(report.Warnings, fmt.Sprintf("Paths resolved from VM %q, block %d. Discovery does not lock the VM or flush guest caches; keep it stopped/paused and prevent automatic wake during inspection.", target.UID, target.Index))
			}
			if jsonOutput {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(report)
			}
			return printDiskInspection(cmd.OutOrStdout(), report)
		},
	}
	cmd.Flags().StringVar(&base, "base", "", "exact original raw base image (read-only)")
	cmd.Flags().StringVar(&overlay, "overlay", "", "stable kubevm-cow-v1 overlay (read-only)")
	cmd.Flags().IntVar(&diskIndex, "disk", -1, "zero-based configured block index for --uid (required if multiple CoW disks exist)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit a structured forensic report")
	cmd.Flags().BoolVar(&options.IncludeBlocks, "blocks", false, "include each touched cluster and its record history")
	cmd.Flags().BoolVar(&options.BlocksOnly, "blocks-only", false, "skip filesystem analysis (works with any guest filesystem)")
	cmd.Flags().IntVar(&options.MaxFiles, "max-files", 1000000, "maximum inventory entries per filesystem, including root")
	return cmd
}

func printDiskInspection(out io.Writer, report *diskimage.Inspection) error {
	// Build the entire human report before writing, so output failures propagate.
	var text strings.Builder
	for _, input := range []struct {
		name     string
		evidence diskimage.Evidence
	}{{"Base", report.Base}, {"Overlay", report.Overlay}} {
		fmt.Fprintf(&text, "%s: %q\n  Size: %d bytes\n  SHA256: %s\n", input.name, input.evidence.Path, input.evidence.Size, input.evidence.SHA256)
	}
	s := report.Storage
	fmt.Fprintf(&text, "\nDisk: %d bytes; cluster: %d bytes\n", s.LogicalSize, s.ClusterSize)
	fmt.Fprintf(&text, "Overlay records: %d; unique clusters written: %d; repeated cluster writes: %d\n", s.Records, s.UniqueClusters, s.RepeatedWrites)
	fmt.Fprintf(&text, "Stored payload (all versions): %d bytes; disk regions touched: %d bytes\n", s.HistoricalSize, s.TouchedBytes)
	fmt.Fprintf(&text, "Current difference from base: %d bytes across %d clusters\n", s.DifferentBytes, s.ChangedClusters)
	if report.Files != nil {
		f := report.Files
		fmt.Fprintf(&text, "\nFilesystem entries: base=%d current=%d; created=%d deleted=%d modified=%d\nContent hashes complete: %t\n", f.BaseEntries, f.CurrentEntries, f.Created, f.Deleted, f.Modified, f.ContentComplete)
		if len(report.Changes) == 0 {
			fmt.Fprintln(&text, "No file-level differences detected.")
		}
		for _, change := range report.Changes {
			fmt.Fprintf(&text, "\n%s %q (size delta %+d bytes; allocated delta %+d bytes)\n", strings.ToUpper(change.Status), change.Path, change.SizeDelta, change.AllocatedDelta)
			if len(change.Fields) != 0 {
				fmt.Fprintf(&text, "  Changed: %s\n", strings.Join(change.Fields, ", "))
			}
			for _, version := range []struct {
				name     string
				metadata *diskimage.FileMetadata
			}{{"Before", change.Before}, {"After", change.After}} {
				m := version.metadata
				if m == nil {
					continue
				}
				fmt.Fprintf(&text, "  %s: type=%s inode=%d mode=%s uid=%d gid=%d links=%d size=%d allocated=%d flags=%#x\n", version.name, m.Type, m.Inode, m.Mode, m.UID, m.GID, m.Links, m.Size, m.Allocated, m.Flags)
				created := m.Created
				if created == "" {
					created = "unavailable"
				}
				fmt.Fprintf(&text, "    Created: %s; modified: %s\n    Accessed: %s; inode changed: %s\n", created, m.Modified, m.Accessed, m.Changed)
				if m.SHA256 != "" {
					fmt.Fprintf(&text, "    SHA256: %s\n", m.SHA256)
				}
				if m.ContentError != "" {
					fmt.Fprintf(&text, "    Content not hashed: %q\n", m.ContentError)
				}
				if m.Type == "symlink" {
					fmt.Fprintf(&text, "    Link target: %q\n", m.LinkTarget)
				}
				if m.Type == "character_device" || m.Type == "block_device" {
					fmt.Fprintf(&text, "    Device: %d:%d\n", m.Major, m.Minor)
				}
				if m.XattrStorageSHA256 != "" {
					fmt.Fprintf(&text, "    Xattr storage SHA256: %s\n", m.XattrStorageSHA256)
				}
			}
		}
	}
	if len(s.Blocks) != 0 {
		fmt.Fprintln(&text, "\nTouched clusters (record ordinals are not timestamps):")
		table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "CLUSTER\tDISK OFFSET\tBYTES\tRECORDS\tFIRST RECORD\tLAST RECORD\tDIFFERENT BYTES")
		for _, b := range s.Blocks {
			fmt.Fprintf(table, "%d\t%d\t%d\t%d\t%d\t%d\t%d\n", b.Cluster, b.Offset, b.Length, b.Records, b.FirstRecord, b.LastRecord, b.DifferentBytes)
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}
	fmt.Fprintln(&text, "\nLimitations / warnings:")
	for _, warning := range report.Warnings {
		fmt.Fprintf(&text, "- %s\n", warning)
	}
	_, err := io.WriteString(out, text.String())
	return err
}