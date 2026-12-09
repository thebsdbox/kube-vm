package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"

	"kube-vm/control"
	"kube-vm/pkg/diskimage"
	"kube-vm/pkg/guestconfig"
	"kube-vm/pkg/identity"
	"kube-vm/pkg/memorycrypt"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"

	builderclient "github.com/thebsdbox/kube-vm-builder/pkg/client"
	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
)

const consoleDetachByte = 0x1d // Ctrl+]

var errConsoleDetach = errors.New("kubevmctl: console detached")

var controlDial = control.Dial
var sshAuthMethodsProvider = defaultSSHAuthMethods
var sshHostKeyCallbackProvider = defaultSSHHostKeyCallback
var sshHostKeyPrompter = promptSSHHostKey
var sshPasswordPrompter = promptSSHPassword
var sshCommandRunner = runSSHCommand

type sshInvocation struct {
	Host          string
	User          string
	Port          int
	Command       []string
	IdentityFile  string
	PrivateKey    string
	IgnoreHostKey bool
}

var (
	socketPath            string
	builderSocket         string
	uid                   string
	detach                bool
	firmware              string
	kernel                string
	initrd                string
	iso                   string
	cmdline               string
	serialConsole         bool
	nestedVirtualization  bool
	memSize               int
	numCPU                int
	snapshot              string
	tapName               string
	macAddress            string
	switchEnabled         bool
	baseDisk              string
	diskSize              string
	autoCOW               bool
	natMode               bool
	vhostNet              bool
	activityTimeout       string
	activityDiskTimeout   string
	activityWakeOnNetwork bool
	vsockPort             uint32
	vsockCID              uint64
	blkdev                flagStrings
	cowblk                flagStrings
)

func newRootCmd() *cobra.Command {
	var configPath string
	rootCmd := &cobra.Command{
		Use:   "kubevmctl",
		Short: "Control kube-vm VMs over the control socket",
		Example: strings.TrimSpace(`
  kubevmctl list
  kubevmctl start --uid vm-123 --kernel bzImage --initrd initrd.cpio.gz
  kubevmctl template save ubuntu --kernel bzImage --mem 4096
  kubevmctl pause --uid vm-123
  kubevmctl console --uid vm-123
`),
		SilenceUsage: true,
	}

	rootCmd.PersistentFlags().StringVarP(&socketPath, "socket", "s", defaultSocketPath(), "path to the kube-vm control socket")
	rootCmd.PersistentFlags().StringVar(&configPath, "config", sharedconfig.DefaultPath, "protected shared JSON configuration")
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		cfg, err := sharedconfig.Load(configPath, cmd.Flags().Changed("config"), true)
		if err != nil {
			return err
		}
		return sharedconfig.Apply(cmd.Flags().Changed, cmd.Flags().Set, map[string]any{
			"socket": cfg.KubeVM.Socket, "builder-socket": cfg.Builder.Socket,
		})
	}
	rootCmd.PersistentFlags().StringVar(&builderSocket, "builder-socket", protocol.DefaultSocket, "path to the separate kube-vm-builder socket")
	rootCmd.PersistentFlags().StringVarP(&uid, "uid", "u", "", "VM UID or unique prefix to target (start uses the literal UID)")

	rootCmd.AddCommand(newListCmd())
	rootCmd.AddCommand(newExamineCmd())
	rootCmd.AddCommand(newStatusCmd())
	rootCmd.AddCommand(newStatsCmd())
	rootCmd.AddCommand(newMemoryKeyCmd())
	rootCmd.AddCommand(newStartCmd())
	rootCmd.AddCommand(newPauseCmd())
	rootCmd.AddCommand(newResumeCmd())
	rootCmd.AddCommand(newActivityTimeoutCmd())
	rootCmd.AddCommand(newConsoleCmd())
	rootCmd.AddCommand(newInitLogsCmd())
	rootCmd.AddCommand(newVSockCmd())
	rootCmd.AddCommand(newInjectFileCmd())
	rootCmd.AddCommand(newSSHCmd())
	rootCmd.AddCommand(newSSHKeyCmd())
	rootCmd.AddCommand(newBuildDiskCmd())
	rootCmd.AddCommand(builderclient.NewImageCommand(func() string { return builderSocket }))
	rootCmd.AddCommand(newProvisionDiskCmd())
	rootCmd.AddCommand(newStopCmd())
	rootCmd.AddCommand(newDeleteCmd())
	rootCmd.AddCommand(newSaveCmd())
	rootCmd.AddCommand(newRestoreCmd())
	rootCmd.AddCommand(newSnapshotCmd())
	rootCmd.AddCommand(newDiskCmd())
	rootCmd.AddCommand(newBaseDiskCmd())
	rootCmd.AddCommand(newTemplateCmd())
	rootCmd.AddCommand(newAgentCmd())

	return rootCmd
}

func newSnapshotCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Inspect local VM snapshot files",
	}
	cmd.AddCommand(newSnapshotInspectCmd())
	return cmd
}

func newSnapshotInspectCmd() *cobra.Command {
	var memoryKeyDir string
	cmd := &cobra.Command{
		Use:   "inspect <path>",
		Short: "Print snapshot metadata",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if memoryKeyDir != "" {
				if err := memorycrypt.Default.Configure(memoryKeyDir); err != nil {
					return err
				}
			}
			info, err := os.Stat(args[0])
			if err != nil {
				return err
			}
			snap, err := vmm.ReadSnapshot(args[0])
			if err != nil {
				return err
			}
			printSnapshotSummary(cmd.OutOrStdout(), args[0], info.Size(), snap)
			return nil
		},
	}
	cmd.Flags().StringVar(&memoryKeyDir, "memory-key-dir", "", "private key directory for offline inspection of encrypted checkpoints")
	return cmd
}

func printSnapshotSummary(w io.Writer, path string, fileSize int64, snap *vmm.VMSnapshot) {
	if snap == nil {
		return
	}
	cfg := snap.Config
	fmt.Fprintf(w, "path=%s\n", path)
	fmt.Fprintf(w, "magic=%s\n", snap.Magic)
	fmt.Fprintf(w, "version=%d\n", snap.Version)
	fmt.Fprintf(w, "architecture=%s\n", snap.Architecture)
	fmt.Fprintf(w, "storage_dir=%s\n", snap.StorageDir)
	if err := snap.ValidateRestore(); err != nil {
		fmt.Fprintf(w, "resumable=false\nrestore_error=%s\n", err)
	} else {
		fmt.Fprintln(w, "resumable=true")
	}
	for i, disk := range snap.Storage {
		fmt.Fprintf(w, "disk[%d]=%s bytes=%d read_only=%t sha256=%s\n", i, disk.File, disk.Size, disk.ReadOnly, disk.SHA256)
	}
	fmt.Fprintf(w, "file_bytes=%d\n", fileSize)
	if !snap.CreatedAt.IsZero() {
		fmt.Fprintf(w, "created_at=%s\n", snap.CreatedAt.Format(time.RFC3339))
	}
	fmt.Fprintf(w, "memory_bytes=%d\n", len(snap.Mem))
	fmt.Fprintf(w, "cpus=%d\n", len(snap.CPU))
	fmt.Fprintf(w, "kernel=%s\n", cfg.KernelPath)
	if cfg.UKIPath != "" {
		fmt.Fprintf(w, "uki=%s\n", cfg.UKIPath)
	}
	fmt.Fprintf(w, "initrd=%s\n", cfg.InitrdPath)
	fmt.Fprintf(w, "firmware=%s\n", cfg.FirmwarePath)
	fmt.Fprintf(w, "iso=%s\n", cfg.ISOPath)
	fmt.Fprintf(w, "cmdline=%s\n", cfg.Cmdline)
	fmt.Fprintf(w, "tap=%s\n", cfg.TapName)
	fmt.Fprintf(w, "nat=%t\n", cfg.NATMode)
	fmt.Fprintf(w, "vhost=%t\n", cfg.VhostNet)
	fmt.Fprintf(w, "vsock_cid=%d\n", cfg.VSOCKCID)
	fmt.Fprintf(w, "vsock_port=%d\n", cfg.VSOCKPort)
	for i, block := range cfg.BlockSpecs {
		fmt.Fprintf(w, "block[%d]=%s\n", i, block)
	}
}

func loadSavedTemplates(socketPath string) ([]map[string]any, error) {
	resp, err := catalogRequest(socketPath, "configs-list", nil)
	return resp.Configs, err
}

func catalogRequest(socketPath, action string, payload map[string]any) (control.Response, error) {
	resp, err := controlDial(socketPath, action, payload)
	if err != nil {
		return resp, fmt.Errorf("daemon configuration catalog: %w", err)
	}
	if !resp.OK {
		return resp, fmt.Errorf("daemon configuration catalog: %s", resp.Error)
	}
	return resp, nil
}

func saveTemplate(socketPath, name string, payload map[string]any) (map[string]any, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("template name is required")
	}
	if payload == nil {
		return nil, fmt.Errorf("template payload is required")
	}
	if _, ok := payload["provision"]; ok {
		return nil, fmt.Errorf("provisioning contents are one-shot and cannot be saved in templates")
	}
	if value, ok := payload["ssh_access"]; ok {
		if value == nil {
			return nil, fmt.Errorf("ssh_access must be an object")
		}
		if _, err := diskimage.ParseSSHAccess(value); err != nil {
			return nil, err
		}
	}
	if err := validateAutoCOWPayload(payload); err != nil {
		return nil, err
	}

	templates, err := loadSavedTemplates(socketPath)
	if err != nil {
		return nil, err
	}
	newItem := map[string]any{
		"name":    name,
		"payload": payload,
		"source":  "template",
	}
	for _, item := range templates {
		if item["source"] == "global" || !strings.EqualFold(strings.TrimSpace(fmt.Sprint(item["name"])), name) {
			continue
		}
		newItem["id"] = item["id"]
		break
	}
	resp, err := catalogRequest(socketPath, "config-save", newItem)
	return resp.Config, err
}

func deleteTemplate(socketPath, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("template name is required")
	}
	templates, err := loadSavedTemplates(socketPath)
	if err != nil {
		return err
	}
	for _, item := range templates {
		if fmt.Sprint(item["id"]) == name || strings.EqualFold(strings.TrimSpace(fmt.Sprint(item["name"])), name) {
			_, err := catalogRequest(socketPath, "config-delete", map[string]any{"id": item["id"]})
			return err
		}
	}
	return fmt.Errorf("configuration %q not found", name)
}

func validateMACFlag() error {
	if switchEnabled && (tapName == "" || natMode || macAddress == "") {
		return fmt.Errorf("--switch requires --tap and --mac without --nat")
	}
	if macAddress == "" {
		return nil
	}
	if _, err := virtio.ParseMAC(macAddress); err != nil {
		return err
	}
	if tapName == "" && !natMode {
		return fmt.Errorf("--mac requires --tap or --nat")
	}
	return nil
}

// validateAutoCOWPayload checks only the CLI contract; storage conversion and
// automatic per-VM overlay paths are the daemon's responsibility.
func validateAutoCOWPayload(payload map[string]any) error {
	value, present := payload["auto_cow"]
	enabled, valid := value.(bool)
	if present && !valid {
		return fmt.Errorf("auto_cow must be a boolean")
	}
	if !enabled {
		return nil
	}
	snapshot, _ := payload["snapshot"].(string)
	if strings.TrimSpace(snapshot) != "" {
		return fmt.Errorf("--auto-cow cannot be combined with --snapshot")
	}
	base, _ := payload["base_disk"].(string)
	customBase, _ := payload["cow_base"].(string)
	if strings.TrimSpace(base) != "" || strings.TrimSpace(customBase) != "" {
		return nil
	}
	// Template payloads decoded from JSON use []any rather than []string.
	var blocks []string
	switch value := payload["block"].(type) {
	case []string:
		blocks = value
	case []any:
		for _, item := range value {
			if block, ok := item.(string); ok {
				blocks = append(blocks, block)
			}
		}
	case string:
		blocks = []string{value}
	}
	for _, block := range blocks {
		if strings.TrimSpace(block) != "" {
			return nil
		}
	}
	return fmt.Errorf("--auto-cow requires --base-disk or a block input (--block or --cow-block)")
}

func templatePayloadFromFlags() (map[string]any, error) {
	if _, err := control.ParseActivityOptions(activityPayload()); err != nil {
		return nil, err
	}
	blockSpecs, err := vmconfig.MergeBlockSpecs([]string(blkdev), []string(cowblk))
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"firmware":              firmware,
		"kernel":                kernel,
		"initrd":                initrd,
		"block":                 blockSpecs,
		"auto_cow":              autoCOW,
		"iso":                   iso,
		"cmdline":               cmdline,
		"serial_console":        serialConsole,
		"nested_virtualization": nestedVirtualization,
		"mem":                   memSize,
		"cpu":                   numCPU,
		"tap":                   tapName,
		"mac":                   macAddress,
		"switch":                switchEnabled,
		"nat":                   natMode,
		"vhost":                 vhostNet,
		"vsock":                 vsockPort,
		"vsock-cid":             vsockCID,
		"activity_timeout":      activityTimeout,
		"activity_disk_timeout": activityDiskTimeout,
		"wake_on_network":       activityWakeOnNetwork,
	}
	if strings.TrimSpace(baseDisk) != "" {
		payload["base_disk"] = baseDisk
	}
	if snapshot != "" {
		payload["snapshot"] = snapshot
	}
	if size := strings.TrimSpace(diskSize); size != "" {
		if _, err := vmconfig.ParseDiskSize(size); err != nil {
			return nil, fmt.Errorf("--disk-size: %w", err)
		}
		if snapshot != "" {
			return nil, fmt.Errorf("--disk-size cannot be combined with --snapshot")
		}
		payload["disk_size"] = size
	}
	if uid != "" {
		payload["uid"] = uid
	}
	if err := validateAutoCOWPayload(payload); err != nil {
		return nil, err
	}
	if err := validateNestedVirtualizationPayload(payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func validateNestedVirtualizationPayload(payload map[string]any) error {
	enabled, err := control.ParseNestedVirtualization(payload)
	if err != nil {
		return err
	}
	snapshot, _ := payload["snapshot"].(string)
	if enabled && strings.TrimSpace(snapshot) != "" {
		return fmt.Errorf("--nested-virtualization cannot be combined with --snapshot")
	}
	return nil
}

func listTemplates(socketPath string) ([]map[string]any, error) {
	return loadSavedTemplates(socketPath)
}

func newBaseDiskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "base-disk",
		Short: "Inspect and list the reusable base-disk images",
	}
	cmd.AddCommand(newBaseDiskListCmd())
	return cmd
}

func newBaseDiskListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List available base disks in /var/lib/kube-vm/base-disks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			disks, err := vmconfig.ListBaseDisks(vmconfig.DefaultBaseDiskDir)
			if err != nil {
				return err
			}
			if len(disks) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no base disks found")
				return nil
			}
			for _, disk := range disks {
				fmt.Fprintln(cmd.OutOrStdout(), disk)
			}
			return nil
		},
	}
	return cmd
}

func newTemplateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "template",
		Short: "Manage saved VM configuration templates",
	}
	cmd.AddCommand(newTemplateListCmd())
	cmd.AddCommand(newTemplateSaveCmd())
	cmd.AddCommand(newTemplateDeleteCmd())
	cmd.AddCommand(newTemplatePromoteCmd())
	cmd.AddCommand(newTemplateStartCmd())
	return cmd
}

func newTemplateListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the daemon configuration catalog (same entries as the web UI)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			templates, err := listTemplates(socketPath)
			if err != nil {
				return err
			}
			if len(templates) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no saved templates")
				return nil
			}
			return printTemplateTable(cmd.OutOrStdout(), templates, terminalStateColors(cmd.OutOrStdout()))
		},
	}
	return cmd
}

func newTemplateSaveCmd() *cobra.Command {
	var guestConfigPath string
	cmd := &cobra.Command{
		Use:   "save <name>",
		Short: "Save the current VM configuration as a template",
		Args:  cobra.ExactArgs(1),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := validateMACFlag(); err != nil {
				return err
			}
			if natMode && tapName != "" {
				return fmt.Errorf("-nat and -tap are mutually exclusive")
			}
			if vhostNet && tapName == "" {
				return fmt.Errorf("-vhost-net requires -tap")
			}
			if vhostNet && natMode {
				return fmt.Errorf("-vhost-net cannot be used with -nat")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := templatePayloadFromFlags()
			if err != nil {
				return err
			}
			if err := setGuestConfigPayload(payload, guestConfigPath); err != nil {
				return err
			}
			if err := addMemoryPayload(cmd, payload); err != nil {
				return err
			}
			item, err := saveTemplate(socketPath, args[0], payload)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved template %s id=%s\n", item["name"], item["id"])
			return nil
		},
	}
	cmd.Flags().StringVarP(&uid, "uid", "u", uid, "VM UID to target")
	cmd.Flags().StringVar(&firmware, "firmware", "", "path to guest firmware image (BIOS/UEFI blob)")
	cmd.Flags().StringVar(&kernel, "kernel", "bzImage", "path to the guest kernel or URL")
	cmd.Flags().StringVar(&initrd, "initrd", "", "path to the guest initrd or URL")
	cmd.Flags().StringVar(&iso, "iso", "", "path to an ISO image file or URL")
	cmd.Flags().StringVar(&cmdline, "cmdline", "console=hvc0 root=/dev/vda reboot=t", "guest kernel command line")
	cmd.Flags().BoolVar(&serialConsole, "serial-console", false, "attach a COM1 serial console and switch the stock cmdline to ttyS0 unless --cmdline overrides it")
	cmd.Flags().BoolVar(&nestedVirtualization, "nested-virtualization", false, "expose host-supported VMX/SVM to the guest (checkpoints unsupported)")
	cmd.Flags().IntVar(&memSize, "mem", 1024, "set the VM's memory size in MiB")
	registerMemoryFlags(cmd)
	cmd.Flags().IntVar(&numCPU, "cpu", 1, "set the number of VCPUs")
	cmd.Flags().StringVar(&activityTimeout, "activity-timeout", "0", "automatically pause after this idle duration (e.g. 5m; 0 disables)")
	registerActivityFlags(cmd)
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "path to a snapshot to restore before starting the VM")
	cmd.Flags().StringVar(&tapName, "tap", "", "attach a virtio-net device backed by TAP (optional name)")
	cmd.Flags().StringVar(&macAddress, "mac", "", "optional guest virtio-net MAC address (requires --tap or --nat)")
	cmd.Flags().BoolVar(&switchEnabled, "switch", false, "register the TAP and guest MAC with kube-vm-switch before running the VM")
	cmd.Flags().StringVar(&baseDisk, "base-disk", "", "select a read-only base disk from /var/lib/kube-vm/base-disks; kube-vm creates a per-VM CoW overlay automatically")
	cmd.Flags().BoolVar(&autoCOW, "auto-cow", false, "use copy-on-write for writable local --block images with automatic per-VM overlay paths")
	cmd.Flags().StringVar(&diskSize, "disk-size", "", "grow the VM's copy-on-write root disk to at least this size, e.g. 10G (--base-disk overlay, or the only CoW block)")
	cmd.Flags().BoolVar(&natMode, "nat", false, "attach a virtio-net device with host NAT (Linux only)")
	cmd.Flags().BoolVar(&vhostNet, "vhost-net", false, "enable vhost-net acceleration for TAP networking (Linux only, requires -tap)")
	cmd.Flags().Uint32Var(&vsockPort, "vsock", 0, "guest vsock proxy port (0 disables unless ginit.vsock_port is set in --cmdline)")
	cmd.Flags().Uint64Var(&vsockCID, "vsock-cid", 0, "guest vsock CID (default 3 when enabled)")
	cmd.Flags().Var(&blkdev, "block", "add a block device (multiple OK), append :ro for read-only")
	cmd.Flags().Var(&cowblk, "cow-block", "add a writable copy-on-write block device as BASE=OVERLAY (multiple OK)")
	cmd.Flags().StringVar(&guestConfigPath, "guest-config", "", guestConfigFlagUsage)
	return cmd
}

func newTemplateDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a saved VM template",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := deleteTemplate(socketPath, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted template %s\n", args[0])
			return nil
		},
	}
	return cmd
}

func newTemplatePromoteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "promote <name-or-id>",
		Short: "Turn a saved or recent configuration into a template",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := listTemplates(socketPath)
			if err != nil {
				return err
			}
			for _, item := range items {
				if fmt.Sprint(item["id"]) != args[0] && !strings.EqualFold(fmt.Sprint(item["name"]), args[0]) {
					continue
				}
				resp, err := catalogRequest(socketPath, "config-promote", map[string]any{"id": item["id"]})
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "promoted template %s id=%s\n", resp.Config["name"], resp.Config["id"])
				return nil
			}
			return fmt.Errorf("configuration %q not found", args[0])
		},
	}
}

func newTemplateStartCmd() *cobra.Command {
	var count int
	var nestedOverride bool
	var guestConfigPath string
	cmd := &cobra.Command{
		Use:   "start <name>",
		Short: "Start one or more VMs from a saved template",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if count < 1 {
				return fmt.Errorf("count must be at least 1")
			}
			templates, err := listTemplates(socketPath)
			if err != nil {
				return err
			}
			var payload map[string]any
			for _, item := range templates {
				if strings.EqualFold(strings.TrimSpace(fmt.Sprint(item["name"])), args[0]) {
					if p, ok := item["payload"].(map[string]any); ok {
						payload = p
					}
					break
				}
			}
			if payload == nil {
				return fmt.Errorf("template %q not found", args[0])
			}
			copyPayload := map[string]any{}
			for k, v := range payload {
				copyPayload[k] = v
			}
			// Never replay an operation-scoped plaintext authorization from an
			// older or externally edited saved template.
			delete(copyPayload, "no_encryption")
			if cmd.Flags().Changed("nested-virtualization") {
				copyPayload["nested_virtualization"] = nestedOverride
			}
			payload = copyPayload
			if err := validateAutoCOWPayload(payload); err != nil {
				return err
			}
			if err := validateNestedVirtualizationPayload(payload); err != nil {
				return err
			}
			if err := addMemoryPayload(cmd, payload); err != nil {
				return err
			}
			if err := setGuestConfigPayload(payload, guestConfigPath); err != nil {
				return err
			}
			guestConfig, err := guestconfig.FromPayload(payload["guest_config"])
			if err != nil {
				return fmt.Errorf("template guest_config: %w", err)
			}
			baseUID := uid
			if count > 1 {
				if baseUID == "" {
					baseUID = strings.TrimSpace(args[0])
				}
			}
			var firstUID string
			for i := 0; i < count; i++ {
				request := map[string]any{}
				for k, v := range payload {
					request[k] = v
				}
				if count == 1 {
					if uid != "" {
						request["uid"] = uid
					}
				} else {
					request["uid"] = fmt.Sprintf("%s-%d", baseUID, i)
					if firstUID == "" {
						firstUID = request["uid"].(string)
					}
					if guestConfig != nil {
						// Give each instance its own hostname; shared static
						// addresses would collide.
						instance, err := guestConfig.ForInstance(strconv.Itoa(i))
						if err != nil {
							return err
						}
						request["guest_config"] = instance
					}
				}
				resp, err := controlDial(socketPath, "start", request)
				if err != nil {
					return err
				}
				if !resp.OK {
					if resp.Error != "" {
						return fmt.Errorf("%s", resp.Error)
					}
					return fmt.Errorf("control request failed")
				}
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), resp.UID); err != nil {
					return err
				}
				if !detach && count == 1 {
					return attachConsole(socketPath, resp.UID)
				}
			}
			if !detach && firstUID != "" {
				return attachConsole(socketPath, firstUID)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&uid, "uid", "u", uid, "VM UID for a single instance, or a prefix for multiple instances")
	cmd.Flags().IntVarP(&count, "count", "c", 1, "number of template instances to start")
	cmd.Flags().BoolVarP(&detach, "detach", "d", false, "start VM(s) and return without attaching console")
	registerMemoryFlags(cmd)
	cmd.Flags().BoolVar(&nestedOverride, "nested-virtualization", false, "expose host-supported VMX/SVM for this launch (checkpoints unsupported)")
	cmd.Flags().StringVar(&guestConfigPath, "guest-config", "", guestConfigFlagUsage+"; replaces the template's guest configuration")
	return cmd
}

func templateSummary(payload any) string {
	m, ok := payload.(map[string]any)
	if !ok || len(m) == 0 {
		return "n/a"
	}
	parts := make([]string, 0, 4)
	if mem, ok := m["mem"]; ok && mem != nil {
		parts = append(parts, fmt.Sprintf("mem=%v", mem))
	}
	if cpu, ok := m["cpu"]; ok && cpu != nil {
		parts = append(parts, fmt.Sprintf("cpu=%v", cpu))
	}
	if tap, ok := m["tap"]; ok && tap != nil && fmt.Sprint(tap) != "" {
		parts = append(parts, fmt.Sprintf("tap=%v", tap))
	} else if nat, ok := m["nat"]; ok && nat != nil && fmt.Sprint(nat) == "true" {
		parts = append(parts, "nat=true")
	}
	if kernel, ok := m["kernel"]; ok && kernel != nil && fmt.Sprint(kernel) != "" {
		parts = append(parts, fmt.Sprintf("kernel=%v", kernel))
	}
	if base, ok := m["base_disk"]; ok && base != nil && fmt.Sprint(base) != "" {
		parts = append(parts, fmt.Sprintf("base=%s", filepath.Base(fmt.Sprint(base))))
	}
	if gc, ok := m["guest_config"]; ok && gc != nil {
		parts = append(parts, "guest-config")
	}
	if len(parts) == 0 {
		return "custom"
	}
	return strings.Join(parts, ", ")
}

func newListCmd() *cobra.Command {
	var uidOnly bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List VMs and their current state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := controlDial(socketPath, "list", nil)
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			if uidOnly {
				if len(resp.VMs) == 0 {
					return nil
				}
				for _, vm := range resp.VMs {
					if _, err := fmt.Fprintln(cmd.OutOrStdout(), vm.UID); err != nil {
						return err
					}
				}
				return nil
			}
			if len(resp.VMs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no VMs")
				return nil
			}
			var table strings.Builder
			w := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "UID\tSTATE\tIP\tUPTIME\tBASE DISK")
			for _, vm := range resp.VMs {
				ip := vm.IPAddress
				if ip == "" {
					ip = "-"
				}
				baseDisk := vm.BaseDisk
				if baseDisk == "" {
					baseDisk = "-"
				}
				uptime := vm.UptimeSec
				if uptime < 0 {
					uptime = 0
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", vm.UID, vm.State, ip,
					(time.Duration(uptime) * time.Second).String(), baseDisk)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), colorInstanceStates(table.String(), terminalStateColors(cmd.OutOrStdout())))
			return err
		},
	}
	// Only list treats --uid/-u as a switch. The inherited targeting flag
	// requires a value so Cobra consumes `--uid VM` rather than leaving VM
	// as a positional argument (especially on nested commands).
	cmd.Flags().BoolVarP(&uidOnly, "uid", "u", false, "print only VM UIDs")
	return cmd
}

func newExamineCmd() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "examine [uid]",
		Short: "Show detailed information about a VM",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			if uid == "" {
				return fmt.Errorf("uid is required")
			}
			resp, err := dialVM(socketPath, "examine", map[string]any{"uid": uid})
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			if resp.VM == nil {
				return fmt.Errorf("control request returned no VM details")
			}
			if jsonOutput {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(resp.VM)
			}
			printVMDetails(cmd.OutOrStdout(), *resp.VM)
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit VM details as JSON")
	return cmd
}

func printVMDetails(w io.Writer, vm control.VMDetails) {
	fmt.Fprintf(w, "uid=%s\n", vm.UID)
	fmt.Fprintf(w, "state=%s\n", vm.State)
	fmt.Fprintf(w, "activity_timeout=%s\n", vm.ActivityTimeout)
	fmt.Fprintf(w, "activity_disk_timeout=%s\nwake_on_network=%t\n", vm.ActivityDiskTimeout, vm.WakeOnNetwork)
	if vm.StartedAt != "" {
		fmt.Fprintf(w, "started_at=%s\n", vm.StartedAt)
	}
	if vm.UptimeSec > 0 {
		fmt.Fprintf(w, "uptime_sec=%d\n", vm.UptimeSec)
	}
	fmt.Fprintf(w, "mem_mib=%d\n", vm.MemMiB)
	fmt.Fprintf(w, "num_cpu=%d\n", vm.NumCPU)
	fmt.Fprintf(w, "firmware=%s\n", vm.Firmware)
	fmt.Fprintf(w, "kernel=%s\n", vm.Kernel)
	fmt.Fprintf(w, "initrd=%s\n", vm.Initrd)
	fmt.Fprintf(w, "iso=%s\n", vm.ISO)
	fmt.Fprintf(w, "cmdline=%s\n", vm.Cmdline)
	fmt.Fprintf(w, "tap=%s\n", vm.Tap)
	fmt.Fprintf(w, "nat=%t\n", vm.NAT)
	fmt.Fprintf(w, "vhost_net=%t\n", vm.VhostNet)
	fmt.Fprintf(w, "vsock_cid=%d\n", vm.VSOCKCID)
	fmt.Fprintf(w, "vsock_port=%d\n", vm.VSOCKPort)
	if vm.GuestConfigPort != 0 {
		fmt.Fprintf(w, "guest_config_port=%d\n", vm.GuestConfigPort)
	}
	fmt.Fprintf(w, "nat_subnet=%s\n", vm.NATSubnet)
	fmt.Fprintf(w, "nat_gateway=%s\n", vm.NATGateway)
	fmt.Fprintf(w, "nat_guest_ip=%s\n", vm.NATGuestIP)
	fmt.Fprintf(w, "host_mem_bytes=%d\n", vm.HostMemBytes)
	if vm.MemoryBalloon.Enabled {
		b := vm.MemoryBalloon
		fmt.Fprintf(w, "memory_balancing=true\nmemory_balloon_ready=%t\nmemory_min_bytes=%d\nmemory_target_bytes=%d\nmemory_actual_bytes=%d\nmemory_available_bytes=%d\nmemory_stats_updated_at=%s\nmemory_balloon_error=%s\n",
			b.Ready, b.MinMemory, b.TargetMemory, b.ActualMemory, b.AvailableMemory, b.StatsUpdatedAt.Format(time.RFC3339), b.Error)
	}
	fmt.Fprintf(w, "host_cpu_sec=%.6f\n", vm.HostCPUSec)
	fmt.Fprintf(w, "host_cpu_pct=%.2f\n", vm.HostCPUPct)
	fmt.Fprintf(w, "last_error=%s\n", vm.LastError)
	for i, block := range vm.Block {
		fmt.Fprintf(w, "block[%d]=%s\n", i, block)
	}
	for i, nic := range vm.NICs {
		fmt.Fprintf(w, "nic[%d].name=%s\n", i, nic.Name)
		fmt.Fprintf(w, "nic[%d].mode=%s\n", i, nic.Mode)
		fmt.Fprintf(w, "nic[%d].rx_packets=%d\n", i, nic.RXPackets)
		fmt.Fprintf(w, "nic[%d].rx_bytes=%d\n", i, nic.RXBytes)
		fmt.Fprintf(w, "nic[%d].tx_packets=%d\n", i, nic.TXPackets)
		fmt.Fprintf(w, "nic[%d].tx_bytes=%d\n", i, nic.TXBytes)
	}
}

func newStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status [uid]",
		Short: "Get the status for a VM",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			resp, err := dialVM(socketPath, "status", map[string]any{"uid": uid})
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "uid=%s\nstate=%s\n", resp.UID, resp.State)
			return nil
		},
	}
	return cmd
}

func newStartCmd() *cobra.Command {
	var provisioning startProvisionFlags
	var sshAccess startSSHFlags
	var noEncryption bool
	var ioUring bool
	var ioUringQueueDepth int
	var guestConfigPath string
	cmd := &cobra.Command{
		Use:     "start [uid]",
		Aliases: []string{"run"},
		Short:   "Start a new VM, or cold-boot a stopped VM using its saved configuration",
		Args:    cobra.MaximumNArgs(1),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if noEncryption && strings.TrimSpace(snapshot) == "" {
				return fmt.Errorf("--no-encryption requires --snapshot")
			}
			if err := addMemoryPayload(cmd, map[string]any{"mem": memSize}); err != nil {
				return err
			}
			if _, err := control.ParseActivityOptions(activityPayload()); err != nil {
				return err
			}
			if nestedVirtualization && strings.TrimSpace(snapshot) != "" {
				return fmt.Errorf("--nested-virtualization cannot be combined with --snapshot")
			}
			if err := validateMACFlag(); err != nil {
				return err
			}
			if err := vmconfig.ValidateIOUringOptions(ioUring, ioUringQueueDepth); err != nil {
				return err
			}
			if natMode && tapName != "" {
				return fmt.Errorf("-nat and -tap are mutually exclusive")
			}
			if vhostNet && tapName == "" {
				return fmt.Errorf("-vhost-net requires -tap")
			}
			if vhostNet && natMode {
				return fmt.Errorf("-vhost-net cannot be used with -nat")
			}
			if len(args) > 0 {
				uid = args[0]
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := templatePayloadFromFlags()
			if err != nil {
				return err
			}
			blockSpecs := payload["block"].([]string)
			if noEncryption {
				payload["no_encryption"] = true
			}
			payload["io_uring_block"] = ioUring
			payload["io_uring_queue_depth"] = ioUringQueueDepth
			if err := addMemoryPayload(cmd, payload); err != nil {
				return err
			}
			entries, err := provisioning.entries(snapshot, baseDisk, blockSpecs)
			if err != nil {
				return err
			}
			if len(entries) > 0 {
				payload["provision"] = entries
			}
			access, err := sshAccess.request(snapshot, baseDisk, blockSpecs)
			if err != nil {
				return err
			}
			if access != nil {
				payload["ssh_access"] = access
			}
			if err := setGuestConfigPayload(payload, guestConfigPath); err != nil {
				return err
			}
			if uid != "" && !hasStartOptions(cmd) {
				payload = map[string]any{"uid": uid}
			}
			resp, err := controlDial(socketPath, "start", payload)
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), resp.UID); err != nil {
				return err
			}
			if !detach {
				return attachConsole(socketPath, resp.UID)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&uid, "uid", "u", uid, "VM UID to target")
	cmd.Flags().StringVar(&firmware, "firmware", "", "path to guest firmware image (BIOS/UEFI blob)")
	cmd.Flags().StringVar(&kernel, "kernel", "bzImage", "path to the guest kernel or URL")
	cmd.Flags().StringVar(&initrd, "initrd", "", "path to the guest initrd or URL")
	cmd.Flags().StringVar(&iso, "iso", "", "path to an ISO image file or URL")
	cmd.Flags().BoolVar(&ioUring, "io-uring-block", false, "enable io_uring block acceleration when available (Linux only)")
	cmd.Flags().IntVar(&ioUringQueueDepth, "io-uring-queue-depth", vmconfig.DefaultIOUringQueueDepth, "io_uring block queue depth (1..256; 0 uses 32)")
	cmd.Flags().StringVar(&cmdline, "cmdline", "console=hvc0 root=/dev/vda reboot=t", "guest kernel command line")
	cmd.Flags().BoolVar(&serialConsole, "serial-console", false, "attach a COM1 serial console and switch the stock cmdline to ttyS0 unless --cmdline overrides it")
	cmd.Flags().BoolVar(&nestedVirtualization, "nested-virtualization", false, "expose host-supported VMX/SVM to the guest (checkpoints unsupported)")
	cmd.Flags().IntVar(&memSize, "mem", 1024, "set the VM's memory size in MiB")
	registerMemoryFlags(cmd)
	cmd.Flags().IntVar(&numCPU, "cpu", 1, "set the number of VCPUs")
	cmd.Flags().StringVar(&activityTimeout, "activity-timeout", "0", "automatically pause after this idle duration (e.g. 5m; 0 disables)")
	registerActivityFlags(cmd)
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "path to a snapshot to restore before starting the VM")
	cmd.Flags().BoolVarP(&detach, "detach", "d", false, "start VM and return without attaching console")
	cmd.Flags().StringVar(&tapName, "tap", "", "attach a virtio-net device backed by TAP (optional name)")
	cmd.Flags().StringVar(&macAddress, "mac", "", "optional guest virtio-net MAC address (requires --tap or --nat)")
	cmd.Flags().BoolVar(&switchEnabled, "switch", false, "register the TAP and guest MAC with kube-vm-switch before running the VM")
	cmd.Flags().StringVar(&baseDisk, "base-disk", "", "select a read-only base disk from /var/lib/kube-vm/base-disks; kube-vm creates a per-VM CoW overlay automatically")
	cmd.Flags().BoolVar(&autoCOW, "auto-cow", false, "use copy-on-write for writable local --block images with automatic per-VM overlay paths")
	cmd.Flags().StringVar(&diskSize, "disk-size", "", "grow the VM's copy-on-write root disk to at least this size, e.g. 10G (--base-disk overlay, or the only CoW block)")
	cmd.Flags().BoolVar(&natMode, "nat", false, "attach a virtio-net device with host NAT (Linux only)")
	cmd.Flags().BoolVar(&vhostNet, "vhost-net", false, "enable vhost-net acceleration for TAP networking (Linux only, requires -tap)")
	cmd.Flags().Uint32Var(&vsockPort, "vsock", 0, "guest vsock proxy port (also inferred from ginit.vsock_port in --cmdline)")
	cmd.Flags().Uint64Var(&vsockCID, "vsock-cid", 0, "guest vsock CID (default 3 when --vsock is set)")
	cmd.Flags().Var(&blkdev, "block", "add a block device (multiple OK), append :ro for read-only")
	cmd.Flags().Var(&cowblk, "cow-block", "add a writable copy-on-write block device as BASE=OVERLAY (multiple OK)")
	provisioning.register(cmd)
	sshAccess.register(cmd)
	cmd.Flags().StringVar(&guestConfigPath, "guest-config", "", guestConfigFlagUsage)
	cmd.Flags().BoolVar(&noEncryption, "no-encryption", false, "select plaintext --snapshot input; encrypted input still requires authentication; future encryption remains enabled")
	return cmd
}

func hasStartOptions(cmd *cobra.Command) bool {
	found := false
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		switch flag.Name {
		case "uid", "detach", "socket", "config", "builder-socket":
		default:
			found = true
		}
	})
	return found
}

func newPauseCmd() *cobra.Command {
	var toDisk, wakeOnNetwork, noEncryption bool
	cmd := &cobra.Command{
		Use:   "pause [uid]",
		Short: "Pause a running VM, retaining RAM unless --to-disk is set",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if noEncryption && !toDisk {
				return fmt.Errorf("--no-encryption requires --to-disk")
			}
			if len(args) > 0 {
				uid = args[0]
			}
			payload := map[string]any{
				"uid": uid, "to_disk": toDisk, "wake_on_network": wakeOnNetwork,
			}
			if noEncryption {
				payload["no_encryption"] = true
			}
			resp, err := dialVM(socketPath, "pause", payload)
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			fmt.Printf("uid=%s\n", resp.UID)
			return nil
		},
	}
	cmd.Flags().BoolVar(&toDisk, "to-disk", false, "spill paused RAM to a private disk file and release resident pages")
	cmd.Flags().BoolVar(&wakeOnNetwork, "wake-on-network", false, "automatically resume on incoming network traffic")
	cmd.Flags().BoolVar(&noEncryption, "no-encryption", false, "write paused RAM as plaintext (requires --to-disk)")
	return cmd
}

func newResumeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "resume [uid]",
		Short: "Resume a paused VM",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			resp, err := dialVM(socketPath, "resume", map[string]any{"uid": uid})
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			fmt.Printf("uid=%s\n", resp.UID)
			return nil
		},
	}
	return cmd
}

func newConsoleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "console [uid]",
		Short: "Attach to the VM console",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			if uid == "" {
				return fmt.Errorf("uid is required")
			}
			return attachConsole(socketPath, uid)
		},
	}
	return cmd
}

func newSSHCmd() *cobra.Command {
	var sshUser string
	var sshPort int
	var sshIdentityFile string
	var ignoreHostKey bool
	cmd := &cobra.Command{
		Use:                   "ssh <uid-or-ip> [-- remote-command ...]",
		Short:                 "Open an SSH session to a VM by UID or IP address",
		Long:                  "Open an SSH session to a VM by UID or IP address. A single remote-command argument is interpreted by the remote shell; multiple arguments are passed literally.",
		Args:                  cobra.MinimumNArgs(1),
		DisableFlagsInUseLine: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			host, details, err := resolveSSHConnection(socketPath, args[0])
			if err != nil {
				return err
			}
			invocation := sshInvocation{Host: host, User: sshUser, Port: sshPort, IdentityFile: sshIdentityFile, IgnoreHostKey: ignoreHostKey}
			if details != nil && details.SSHUser != "" {
				if invocation.User == "" {
					invocation.User = details.SSHUser
				}
				if invocation.IdentityFile == "" {
					invocation.PrivateKey = details.SSHPrivateKey
				}
			}
			if len(args) > 1 {
				invocation.Command = append([]string(nil), args[1:]...)
			}
			return sshCommandRunner(invocation)
		},
	}
	cmd.Flags().StringVarP(&sshUser, "user", "l", "", "SSH username to prepend to the destination")
	cmd.Flags().IntVarP(&sshPort, "port", "p", 22, "SSH port")
	cmd.Flags().StringVarP(&sshIdentityFile, "identity-file", "i", "", "path to an SSH private key to use for key-based login")
	cmd.Flags().BoolVar(&ignoreHostKey, "insecure-ignore-host-key", false, "skip SSH host key verification")
	return cmd
}

func newSSHKeyCmd() *cobra.Command {
	var public bool
	cmd := &cobra.Command{
		Use:   "ssh-key [uid]",
		Short: "Print the SSH key material for a VM",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			if uid == "" {
				return fmt.Errorf("uid is required")
			}
			resp, err := dialVM(socketPath, "examine", map[string]any{"uid": uid})
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			if resp.VM == nil {
				return fmt.Errorf("vm %s has no SSH key material available", uid)
			}
			key := resp.VM.SSHPrivateKey
			if public {
				key = resp.VM.SSHPublicKey
			}
			if strings.TrimSpace(key) == "" {
				return fmt.Errorf("vm %s has no SSH key material available", uid)
			}
			if _, err := fmt.Fprint(cmd.OutOrStdout(), key); err != nil {
				return err
			}
			if !strings.HasSuffix(key, "\n") {
				if _, err := fmt.Fprintln(cmd.OutOrStdout()); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&public, "public", false, "print the public key instead of the private key")
	return cmd
}

func newBuildDiskCmd() *cobra.Command {
	return builderclient.NewBuildCommand(func() string { return builderSocket })
}

func newStopCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stop [uid]...",
		Short: "Stop one or more running VMs",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			targets := append([]string(nil), args...)
			if uid != "" {
				targets = append([]string{uid}, targets...)
			}
			if len(targets) == 0 {
				return fmt.Errorf("at least one uid is required")
			}
			for _, target := range targets {
				if target == "" {
					continue
				}
				resp, err := dialVM(socketPath, "shutdown", map[string]any{"uid": target})
				if err != nil {
					return err
				}
				if !resp.OK {
					if resp.Error != "" {
						return fmt.Errorf("%s", resp.Error)
					}
					return fmt.Errorf("control request failed")
				}
				fmt.Printf("uid=%s\n", resp.UID)
			}
			return nil
		},
	}
	return cmd
}

func newSaveCmd() *cobra.Command {
	var noEncryption bool
	cmd := &cobra.Command{
		Use:   "save [uid] --path <path>",
		Short: "Save VM state to a snapshot",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			path, err := cmd.Flags().GetString("path")
			if err != nil || path == "" {
				return fmt.Errorf("save requires --path")
			}
			payload := map[string]any{"uid": uid, "path": path}
			if noEncryption {
				payload["no_encryption"] = true
			}
			resp, err := dialVM(socketPath, "save", payload)
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			fmt.Printf("uid=%s\n", resp.UID)
			return nil
		},
	}
	cmd.Flags().String("path", "", "snapshot path for save/restore operations")
	cmd.Flags().BoolVar(&noEncryption, "no-encryption", false, "write a plaintext snapshot instead of encrypted output")
	return cmd
}

func newRestoreCmd() *cobra.Command {
	var noEncryption bool
	cmd := &cobra.Command{
		Use:   "restore [uid] --path <path>",
		Short: "Restore VM state from a snapshot",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				uid = args[0]
			}
			path, err := cmd.Flags().GetString("path")
			if err != nil || path == "" {
				return fmt.Errorf("restore requires --path")
			}
			payload := map[string]any{"uid": uid, "path": path}
			if noEncryption {
				payload["no_encryption"] = true
			}
			resp, err := dialVM(socketPath, "restore", payload)
			if err != nil {
				return err
			}
			if !resp.OK {
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				return fmt.Errorf("control request failed")
			}
			fmt.Printf("uid=%s\n", resp.UID)
			return nil
		},
	}
	cmd.Flags().String("path", "", "snapshot path for save/restore operations")
	cmd.Flags().BoolVar(&noEncryption, "no-encryption", false, "select plaintext snapshot input; encrypted input still requires authentication; future encryption remains enabled")
	return cmd
}

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "kubevmctl:", err)
		os.Exit(1)
	}
}

func resolveSSHTarget(socketPath, target, user string) (string, error) {
	host, _, err := resolveSSHConnection(socketPath, target)
	return host, err
}

func runSSHCommand(invocation sshInvocation) error {
	sshUser, err := resolveSSHUser(invocation.User)
	if err != nil {
		return err
	}
	invocation.User = sshUser

	authMethods, cleanup, err := sshAuthMethodsProvider(invocation)
	if err != nil {
		return err
	}
	defer cleanup()

	hostKeyCallback, err := sshHostKeyCallbackProvider(invocation)
	if err != nil {
		return err
	}

	client, err := ssh.Dial("tcp", net.JoinHostPort(invocation.Host, strconv.Itoa(invocation.Port)), &ssh.ClientConfig{
		User:            sshUser,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("ssh dial %s: %w", invocation.Host, err)
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("ssh session: %w", err)
	}
	defer session.Close()

	session.Stdin = os.Stdin
	session.Stdout = os.Stdout
	session.Stderr = os.Stderr

	usePTY := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	var stopResize func()
	if usePTY {
		oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			return fmt.Errorf("ssh raw terminal: %w", err)
		}
		defer term.Restore(int(os.Stdin.Fd()), oldState)

		width, height, err := term.GetSize(int(os.Stdout.Fd()))
		if err != nil {
			width, height = 80, 24
		}
		modes := ssh.TerminalModes{
			ssh.ECHO:          1,
			ssh.TTY_OP_ISPEED: 14400,
			ssh.TTY_OP_OSPEED: 14400,
		}
		termType := os.Getenv("TERM")
		if termType == "" {
			termType = "xterm-256color"
		}
		if err := session.RequestPty(termType, height, width, modes); err != nil {
			return fmt.Errorf("ssh request pty: %w", err)
		}
		stopResize = forwardSSHWindowChanges(session, int(os.Stdout.Fd()))
		defer stopResize()
	}

	if len(invocation.Command) == 0 {
		if err := session.Shell(); err != nil {
			return fmt.Errorf("ssh shell: %w", err)
		}
		return session.Wait()
	}

	return session.Run(sshRemoteCommand(invocation.Command))
}

func resolveSSHUser(explicit string) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		return explicit, nil
	}
	if envUser := strings.TrimSpace(os.Getenv("USER")); envUser != "" {
		return envUser, nil
	}
	currentUser, err := user.Current()
	if err == nil && strings.TrimSpace(currentUser.Username) != "" {
		return currentUser.Username, nil
	}
	return "", fmt.Errorf("ssh user is required; use --user")
}

func defaultSSHAuthMethods(invocation sshInvocation) ([]ssh.AuthMethod, func(), error) {
	return identity.DefaultAuthMethods(identity.Invocation{
		Host:         invocation.Host,
		User:         invocation.User,
		Port:         invocation.Port,
		Command:      invocation.Command,
		IdentityFile: invocation.IdentityFile,
		PrivateKey:   invocation.PrivateKey,
	})
}

func newSSHPasswordProvider(invocation sshInvocation) func() (string, error) {
	return identity.NewPasswordProvider(identity.Invocation{
		Host:         invocation.Host,
		User:         invocation.User,
		Port:         invocation.Port,
		Command:      invocation.Command,
		IdentityFile: invocation.IdentityFile,
		PrivateKey:   invocation.PrivateKey,
	})
}

func resolveSSHPassword(invocation sshInvocation) (string, error) {
	if password := os.Getenv("KUBEVM_SSH_PASSWORD"); password != "" {
		return password, nil
	}
	return sshPasswordPrompter(invocation)
}

func promptSSHPassword(invocation sshInvocation) (string, error) {
	return identity.PromptPassword(identity.Invocation{
		Host:         invocation.Host,
		User:         invocation.User,
		Port:         invocation.Port,
		Command:      invocation.Command,
		IdentityFile: invocation.IdentityFile,
		PrivateKey:   invocation.PrivateKey,
	})
}

func sshIdentityKeySources(invocation sshInvocation) []string {
	return identity.IdentityKeySources(identity.Invocation{
		Host:         invocation.Host,
		User:         invocation.User,
		Port:         invocation.Port,
		Command:      invocation.Command,
		IdentityFile: invocation.IdentityFile,
		PrivateKey:   invocation.PrivateKey,
	})
}

func parseSSHKeySpec(spec string) (ssh.Signer, error) {
	return identity.ParseKeySpec(spec)
}

func generateVMSSHKeyPair() (string, string, error) {
	return identity.GenerateKeyPair()
}

func defaultSSHKeyPaths() []string {
	return identity.DefaultKeyPaths()
}

func readSSHSigner(path string) (ssh.Signer, error) {
	return identity.ReadSigner(path)
}

func defaultSSHHostKeyCallback(invocation sshInvocation) (ssh.HostKeyCallback, error) {
	return identity.DefaultHostKeyCallback(identity.Invocation{
		Host:          invocation.Host,
		User:          invocation.User,
		Port:          invocation.Port,
		Command:       invocation.Command,
		IdentityFile:  invocation.IdentityFile,
		PrivateKey:    invocation.PrivateKey,
		IgnoreHostKey: invocation.IgnoreHostKey,
	})
}

func shouldIgnoreSSHHostKey() bool {
	return identity.ShouldIgnoreHostKey()
}

func approveUnknownSSHHost(hostname string, key ssh.PublicKey) (bool, error) {
	return identity.ApproveUnknownHost(hostname, key)
}

func shouldAutoAcceptUnknownSSHHosts() bool {
	return identity.ShouldAutoAcceptUnknownHosts()
}

func promptSSHHostKey(hostname string, key ssh.PublicKey) (bool, error) {
	return identity.PromptHostKey(hostname, key)
}

func appendKnownHost(path, hostname string, key ssh.PublicKey) error {
	return identity.AppendKnownHost(path, hostname, key)
}

func displaySSHHost(hostname string) string {
	return identity.DisplayHost(hostname)
}

func forwardSSHWindowChanges(session *ssh.Session, fd int) func() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-sigCh:
				width, height, err := term.GetSize(fd)
				if err != nil {
					continue
				}
				_ = session.WindowChange(height, width)
			}
		}
	}()
	return func() {
		close(done)
		signal.Stop(sigCh)
	}
}

func sshRemoteCommand(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return shellQuoteArgs(args)
}

func shellQuoteArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, shellQuote(arg))
	}
	return strings.Join(quoted, " ")
}

func shellQuote(arg string) string {
	if arg == "" {
		return "''"
	}
	if strings.IndexFunc(arg, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%_+=:,./-", r))
	}) == -1 {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'"'"'`) + "'"
}

func attachConsole(socketPath, uid string) error {
	if uid == "" {
		return fmt.Errorf("uid is required to attach to a VM")
	}
	resp, err := dialVM(socketPath, "connect", map[string]any{"uid": uid})
	if err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error != "" {
			return fmt.Errorf("%s", resp.Error)
		}
		return fmt.Errorf("control request failed")
	}
	uid = resp.UID

	consolePath := socketPath + "." + uid + ".console"
	conn, err := net.DialTimeout("unix", consolePath, 2*time.Second)
	if err != nil {
		return fmt.Errorf("console connection: %w", err)
	}
	defer conn.Close()
	fmt.Fprintf(os.Stderr, "connected to vm %s console (press Ctrl+] to detach)\n", uid)

	if term.IsTerminal(int(os.Stdin.Fd())) {
		old, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			return err
		}
		defer term.Restore(int(os.Stdin.Fd()), old)
	}

	errCh := make(chan error, 2)
	go func() {
		r := bufio.NewReader(os.Stdin)
		buf := []byte{0}
		for {
			b, err := r.ReadByte()
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) {
					errCh <- nil
					return
				}
				errCh <- err
				return
			}

			if b == consoleDetachByte {
				_ = conn.Close()
				errCh <- errConsoleDetach
				return
			}

			buf[0] = b
			if _, err := conn.Write(buf); err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
					errCh <- nil
					return
				}
				errCh <- err
				return
			}
		}

		/* unreachable */
	}()
	go func() {
		_, err := io.Copy(os.Stdout, conn)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, os.ErrClosed) && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	for i := 0; i < 2; i++ {
		err := <-errCh
		if errors.Is(err, errConsoleDetach) {
			fmt.Fprintln(os.Stderr, "console detached; VM continues running")
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func defaultSocketPath() string {
	if s := os.Getenv("KUBEVM_SOCKET"); s != "" {
		return s
	}
	return protocol.DefaultControlSocket
}

// flagStrings is a flag.Value that collects strings.
type flagStrings []string

func (*flagStrings) String() string {
	return ""
}

func (*flagStrings) Type() string {
	return "stringArray"
}

func (fs *flagStrings) Set(s string) error {
	*fs = append(*fs, s)
	return nil
}

const guestConfigFlagUsage = "JSON guest configuration served to kube-vm-init over vsock (network, DNS, hostname, root, entrypoint and fallback entrypoints)"

// setGuestConfigPayload loads a --guest-config file into payload.
func setGuestConfigPayload(payload map[string]any, path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if snapshot, _ := payload["snapshot"].(string); strings.TrimSpace(snapshot) != "" {
		return fmt.Errorf("--guest-config cannot be combined with --snapshot")
	}
	cfg, err := guestconfig.LoadFile(path)
	if err != nil {
		return err
	}
	payload["guest_config"] = cfg
	return nil
}
