package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
	"kube-vm/control"
	kubevm "kube-vm/kubevm"
	"kube-vm/pkg/guestconfig"
	"kube-vm/pkg/logging"
	"kube-vm/switchclient"
	"kube-vm/vmconfig"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "config" {
		if err := runConfig(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "kube-vm config: %v\n", err)
			os.Exit(2)
		}
		return
	}
	opts := kubevm.DefaultOptions()
	var blkdev flagStrings
	var cowblk flagStrings
	var vsockForwards flagStrings
	var guestConfigPath string
	vsockPort := uint(opts.VSOCKPort)
	var configPath string
	flag.StringVar(&configPath, "config", sharedconfig.DefaultPath, "protected shared JSON configuration")
	logLevel, logFormat := "info", logging.FormatJSON
	flag.StringVar(&logLevel, "log-level", logLevel, "minimum log severity: "+logging.Levels)
	flag.StringVar(&logFormat, "log-format", logFormat, "log output format: json or text")

	flag.IntVar(&opts.MemSize, "mem", opts.MemSize, "set the VM's memory size in MiB")
	registerMemoryFlags(flag.CommandLine, &opts)
	flag.IntVar(&opts.NumCPU, "cpu", opts.NumCPU, "set the number of VCPUs")
	flag.BoolVar(&opts.NestedVirtualization, "nested-virtualization", false, "expose host-supported VMX/SVM to the guest (checkpoints unsupported)")
	flag.StringVar(&opts.FirmwarePath, "firmware", opts.FirmwarePath, "boot guest from firmware image (BIOS/UEFI blob)")
	flag.StringVar(&opts.KernelPath, "kernel", opts.KernelPath, "load bzImage from file or URL")
	flag.StringVar(&opts.InitrdPath, "initrd", opts.InitrdPath, "load initial ramdisk from file or URL")
	flag.StringVar(&opts.ISOPath, "iso", opts.ISOPath, "attach ISO image from file or URL as read-only block device")
	flag.StringVar(&opts.SnapshotPath, "snapshot", "", "resume a saved checkpoint and its sibling disk directory (no kernel/initrd required)")
	flag.BoolVar(&opts.NoEncryption, "no-encryption", false, "restore plaintext snapshot input (requires --snapshot; future writes remain encrypted by default)")
	flag.StringVar(&opts.Cmdline, "cmdline", opts.Cmdline, "set the kernel command line")
	flag.BoolVar(&opts.SerialConsole, "serial-console", opts.SerialConsole, "attach a COM1 serial console and switch the stock cmdline to ttyS0 unless --cmdline overrides it")
	flag.StringVar(&opts.TapName, "tap", opts.TapName, "attach a virtio-net device backed by TAP (optional name)")
	flag.StringVar(&opts.MAC, "mac", opts.MAC, "optional guest virtio-net MAC address (requires -tap or -nat)")
	flag.BoolVar(&opts.NATMode, "nat", opts.NATMode, "attach a virtio-net device with host NAT (Linux only)")
	flag.BoolVar(&opts.VhostNet, "vhost-net", opts.VhostNet, "enable vhost-net acceleration for TAP networking (Linux only, requires -tap)")
	flag.Uint64Var(&opts.VSOCKCID, "vsock-cid", opts.VSOCKCID, "attach a virtio-vsock device with guest CID (0 disables, 1/2 reserved)")
	flag.UintVar(&vsockPort, "vsock", vsockPort, "attach a virtio-vsock device and expose the guest socket proxy on this port (also inferred from ginit.vsock_port)")
	flag.Var(&vsockForwards, "vsock-connect", "allow guest connections to host CID 2 at PORT=/absolute/host.sock (repeatable; local mode only)")
	flag.StringVar(&guestConfigPath, "guest-config", "", "serve this JSON guest configuration to kube-vm-init over vsock (local mode only)")
	flag.StringVar(&opts.SocketPath, "socket", opts.SocketPath, "path to the kube-vm control socket")
	flag.StringVar(&opts.SwitchSocket, "switch-socket", "", "kube-vm-switch Unix socket (empty disables switch registration; usual path: "+switchclient.DefaultSocket+")")
	flag.StringVar(&opts.WebHost, "web-host", opts.WebHost, "host to bind the web frontend")
	flag.IntVar(&opts.WebPort, "web-port", opts.WebPort, "enable web frontend on this port (0 disables)")
	flag.StringVar(&opts.WebToken, "web-token", opts.WebToken, "optional bearer token required for web API access")
	flag.StringVar(&opts.TLSCert, "tls-cert", "", "TLS certificate PEM path (requires --tls-key)")
	flag.StringVar(&opts.TLSKey, "tls-key", "", "TLS private key PEM path (requires --tls-cert)")
	flag.StringVar(&opts.VMDir, "vm-dir", "", "VM disk directory (unset preserves legacy defaults/environment)")
	flag.StringVar(&opts.ImageDir, "image-dir", "", "base image directory (unset preserves legacy defaults/environment)")
	flag.StringVar(&opts.SnapshotDir, "snapshot-dir", "", "base for relative snapshot paths (unset preserves legacy behavior)")
	flag.StringVar(&opts.MemoryKeyDir, "memory-key-dir", opts.MemoryKeyDir, "private persistent AES key directory; require encrypted RAM spills and checkpoints (manage with kubevmctl memory-key)")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: kube-vm [start|run|boot] [flags]\n       kube-vm config init|reset [--config PATH] [--data-dir PATH] [--runtime-dir PATH] [--memory-key-dir PATH] [--force]")
		flag.PrintDefaults()
	}
	flag.BoolVar(&opts.ServerMode, "server", opts.ServerMode, "run kube-vm in server mode and accept control requests over a UNIX socket")
	flag.Var(&blkdev, "block", "add a block device (multiple OK)")
	flag.Var(&cowblk, "cow-block", "add a writable copy-on-write block device as BASE=OVERLAY (multiple OK)")
	registerBlockIOFlags(flag.CommandLine, &opts)
	if err := flag.CommandLine.Parse(standaloneArgs(os.Args[1:])); err != nil {
		fmt.Fprintf(os.Stderr, "kube-vm: %v\n", err)
		os.Exit(2)
	}
	if _, err := logging.Setup(os.Stderr, logLevel, logFormat); err != nil {
		fmt.Fprintf(os.Stderr, "kube-vm: %v\n", err)
		os.Exit(2)
	}
	if err := validateMemoryFlags(flag.CommandLine, opts); err != nil {
		slog.Error("Invalid configuration", "error", err)
		os.Exit(2)
	}
	opts.VSOCKPort = uint32(vsockPort)
	opts.VSOCKForwards = []string(vsockForwards)
	if guestConfigPath != "" {
		guestConfig, err := guestconfig.LoadFile(guestConfigPath)
		if err != nil {
			slog.Error("Invalid configuration", "error", err)
			os.Exit(2)
		}
		opts.GuestConfig = guestConfig
	}
	if err := configureOptions(flag.CommandLine, configPath, &opts); err != nil {
		slog.Error("Invalid configuration", "error", err)
		os.Exit(2)
	}
	if opts.NoEncryption && (opts.SnapshotPath == "" || opts.ServerMode) {
		slog.Error("Invalid configuration: --no-encryption requires standalone --snapshot restore")
		os.Exit(2)
	}
	if len(opts.VSOCKForwards) > 0 && opts.ServerMode {
		slog.Error("Invalid configuration: --vsock-connect requires --server=false")
		os.Exit(2)
	}
	if opts.GuestConfig != nil && (opts.ServerMode || opts.SnapshotPath != "") {
		slog.Error("Invalid configuration: --guest-config requires --server=false without --snapshot")
		os.Exit(2)
	}
	if err := vmconfig.ValidateIOUringOptions(opts.IOUring, opts.IOUringQueueDepth); err != nil {
		slog.Error("Invalid configuration", "error", err)
		os.Exit(2)
	}
	blockSpecs, err := vmconfig.MergeBlockSpecs([]string(blkdev), []string(cowblk))
	if err != nil {
		slog.Error("Invalid configuration", "error", err)
		os.Exit(2)
	}
	opts.BlockSpecs = append(opts.BlockSpecs[:0], blockSpecs...)

	if err := os.MkdirAll(filepath.Dir(opts.SocketPath), 0o755); err != nil {
		slog.Error("Failed to create runtime directory", "path", filepath.Dir(opts.SocketPath), "error", err)
		os.Exit(2)
	}

	logFile := setupLogging(filepath.Dir(opts.SocketPath), logLevel, logFormat)
	mode := "standalone"
	if opts.ServerMode {
		mode = "server"
	}
	slog.Info("kube-vm starting", "mode", mode, "log_level", logLevel, "log_file", logFile)

	ctx, stop := signal.NotifyContext(context.Background(), unix.SIGINT, unix.SIGTERM, unix.SIGHUP)
	defer stop()

	if err := kubevm.Run(ctx, opts); err != nil {
		slog.Error("kube-vm exited with error", "error", err)
		os.Exit(1)
	}
	slog.Info("kube-vm exited")
}

func registerBlockIOFlags(flags *flag.FlagSet, opts *kubevm.Options) {
	flags.BoolVar(&opts.IOUring, "io-uring-block", false, "enable io_uring block acceleration when available (Linux only)")
	flags.IntVar(&opts.IOUringQueueDepth, "io-uring-queue-depth", vmconfig.DefaultIOUringQueueDepth, "io_uring block queue depth (1..256; 0 uses 32)")
}

func registerMemoryFlags(flags *flag.FlagSet, opts *kubevm.Options) {
	flags.BoolVar(&opts.MemoryBalancing, "memory-balancing", false, "opt in to automatic virtio balloon memory redistribution")
	flags.IntVar(&opts.MemoryMinMiB, "memory-min", 0, "minimum guest memory in MiB (requires memory-balancing; default half of mem)")
}

func validateMemoryFlags(flags *flag.FlagSet, opts kubevm.Options) error {
	payload := map[string]any{"mem": opts.MemSize, "memory_balancing": opts.MemoryBalancing}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "memory-min" {
			payload["memory_min"] = opts.MemoryMinMiB
		}
	})
	_, _, err := control.ParseMemoryOptions(payload)
	return err
}

func runConfig(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, "Usage: kube-vm config init|reset [--config PATH] [--data-dir PATH] [--runtime-dir PATH] [--memory-key-dir PATH] [--force]\ninit refuses existing configuration/keys. reset requires --force; preserves signing identity, memory key directory, disks and snapshots. Malformed configuration recovery requires --memory-key-dir PATH. Stop services first.")
		return nil
	}
	if args[0] != "init" && args[0] != "reset" {
		return fmt.Errorf("expected init or reset")
	}
	o := sharedconfig.BootstrapOptions{Reset: args[0] == "reset"}
	flags := flag.NewFlagSet("config "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	flags.StringVar(&o.ConfigPath, "config", sharedconfig.DefaultPath, "protected configuration path")
	flags.StringVar(&o.DataDir, "data-dir", "", "private data directory (default /var/lib/kube-vm; reset retains saved layout)")
	flags.StringVar(&o.RuntimeDir, "runtime-dir", "", "private runtime directory (default /run/kube-vm; reset retains saved layout)")
	flags.StringVar(&o.MemoryKeyDir, "memory-key-dir", "", "persistent memory encryption key directory (reset retains configured path; required for malformed configuration recovery)")
	flags.BoolVar(&o.Force, "force", false, "confirm reset of API tokens, TLS and configuration; never delete VM data or signing keys")
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected configuration arguments")
	}
	if err := sharedconfig.Bootstrap(o); err != nil {
		return err
	}
	cfg, err := sharedconfig.Load(o.ConfigPath, true, false)
	if err != nil {
		return err
	}
	if cfg.Layout == nil {
		return fmt.Errorf("configuration written without a managed data directory")
	}
	if _, err := vmconfig.OpenBootCatalog(cfg.Layout.DataDir); err != nil {
		return fmt.Errorf("configuration written, but boot directories could not be initialized: %w", err)
	}
	fmt.Fprintln(out, "Configuration ready:", o.ConfigPath, "(restart services; trust the generated localhost certificate explicitly)")
	return nil
}

func configureOptions(flags *flag.FlagSet, path string, opts *kubevm.Options) error {
	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	cfg, err := sharedconfig.Load(path, explicit["config"], false)
	if err != nil {
		return err
	}
	if err := sharedconfig.Apply(func(name string) bool { return explicit[name] }, flags.Set, cfg.VMFlags()); err != nil {
		return err
	}
	opts.LegacyImageDir = ""
	if cfg.Layout != nil {
		opts.DataDir = cfg.Layout.DataDir
	}
	if !explicit["image-dir"] {
		_, opts.LegacyImageDir = cfg.ImageDirectories()
	}
	opts.BuilderSocket = cfg.Builder.ProxySocket(protocol.DefaultSocket)
	return nil
}

type flagStrings []string

func (*flagStrings) String() string {
	return ""
}

func (fs *flagStrings) Set(s string) error {
	*fs = append(*fs, s)
	return nil
}

func standaloneArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	switch args[0] {
	case "start", "run", "boot":
		return args[1:]
	default:
		return args
	}
}

// setupLogging mirrors logs to stderr and kube-vm.log in the runtime directory.
// Level and format were validated by the caller; it returns the log file path,
// or "" when only stderr is available.
func setupLogging(runtimeDir, level, format string) string {
	logFile := filepath.Join(runtimeDir, "kube-vm.log")
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		slog.Warn("Log file unavailable; logging to stderr only", "path", logFile, "error", err)
		return ""
	}
	if _, err := logging.Setup(io.MultiWriter(os.Stderr, f), level, format); err != nil {
		_ = f.Close()
		slog.Warn("Log file setup failed; logging to stderr only", "path", logFile, "error", err)
		return ""
	}
	return logFile
}
