package vmconfig

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"kube-vm/os/firmware"
	"kube-vm/os/linux"
	"kube-vm/pkg/guestconfig"
	"kube-vm/virtio"
	"kube-vm/vmm"
	"kube-vm/vmnet"
)

// Options describes a VM build request independent of its caller (CLI/daemon/web).
type Options struct {
	UID        string
	NetworkUID string
	// Snapshot bypasses decoding SnapshotPath when supplied. SnapshotPath still
	// locates sibling storage assets (an empty path means the working directory).
	SnapshotPath string
	Snapshot     *vmm.VMSnapshot
	NoEncryption bool // plaintext checkpoint input, not a future persistence policy
	// RestoreTapName overrides only a saved TAP backend, never the network mode.
	RestoreTapName       string
	FirmwarePath         string
	KernelPath           string
	UKIPath              string
	InitrdPath           string
	BlockSpecs           []string
	ISOPath              string
	IOUring              bool
	IOUringQueueDepth    int
	Cmdline              string
	SerialConsole        bool
	MemMiB               int
	MemoryBalancing      bool
	MemoryMinMiB         int
	NestedVirtualization bool
	NumCPU               int
	TapName              string
	MAC                  string
	Switch               bool
	NATMode              bool
	VhostNet             bool
	NetworkInterfaces    []virtio.NetworkConfig
	VSOCKCID             uint64
	VSOCKPort            uint32
	VSOCKForwards        []string
	// VSOCKSocket is the host Unix socket path for connections to VSOCKPort.
	VSOCKSocket string
	// InitLogService receives kube-vm-init log streams. It is attached only
	// with the guest vsock proxy (VSOCKPort); the guest learns the host port
	// from ginit.log_port, which defaults to DefaultInitLogPort.
	InitLogService virtio.VSockService
	// GuestConfig is served to kube-vm-init over virtio-vsock on host port
	// ginit.config_port (default guestconfig.DefaultPort). It attaches a vsock
	// device even without VSOCKPort and is ignored on snapshot restore.
	GuestConfig *guestconfig.Config
	ConsoleIn   io.Reader
	ConsoleOut  io.Writer
	// OnBlockDevice transfers access to newly opened storage for caller cleanup.
	OnBlockDevice func(*virtio.BlockDevice)
}

const (
	// DefaultInitLogPort is the host vsock port (CID 2) for kube-vm-init logs.
	DefaultInitLogPort          = 1025
	DefaultIOUringQueueDepth    = 32
	DefaultVirtioConsoleCmdline = "console=hvc0 root=/dev/vda reboot=t"
	DefaultSerialConsoleCmdline = "console=ttyS0 root=/dev/vda reboot=t"
)

// ValidateIOUringOptions checks host backend options before opening guest assets.
// A zero depth selects the default; disabled acceleration ignores the depth.
func ValidateIOUringOptions(enabled bool, depth int) error {
	if enabled && (depth < 0 || depth > 256) {
		return fmt.Errorf("kube-vm: io-uring queue depth must be between 1 and 256 (0 uses %d)", DefaultIOUringQueueDepth)
	}
	return nil
}

// Build creates a vmm.Config and optional network metadata from a normalized options set.
func Build(opts Options) (vmm.Config, vmnet.Config, error) {
	if err := opts.ValidateUKIBoot(); err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	if opts.NestedVirtualization && (opts.Snapshot != nil || opts.SnapshotPath != "") {
		return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: nested virtualization cannot be combined with snapshot restore")
	}
	if opts.NoEncryption && opts.Snapshot == nil && opts.SnapshotPath == "" {
		return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: no_encryption requires a snapshot restore")
	}
	if err := ValidateMemoryBalancingOptions(opts.MemoryBalancing, opts.MemoryMinMiB, opts.MemMiB); err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	if _, err := ParseVSockForwards(opts.VSOCKForwards); err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	if len(opts.VSOCKForwards) != 0 && (opts.Snapshot != nil || opts.SnapshotPath != "") {
		return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: vsock host forwards cannot be restored from a snapshot")
	}
	if err := ValidateIOUringOptions(opts.IOUring, opts.IOUringQueueDepth); err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	if opts.IOUringQueueDepth == 0 {
		opts.IOUringQueueDepth = DefaultIOUringQueueDepth
	}
	var err error
	opts.SnapshotPath, err = ResolveSnapshotPath(opts.SnapshotPath)
	if err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	state := opts.Snapshot
	if state == nil && opts.SnapshotPath != "" {
		var err error
		state, err = vmm.ReadSnapshotWithOptions(opts.SnapshotPath, vmm.SnapshotOptions{NoEncryption: opts.NoEncryption})
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
	}
	if state == nil {
		return build(opts, nil)
	}
	if opts.NoEncryption && state.ProtectedMemory {
		return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: protected memory cannot be restored from a plaintext snapshot")
	}
	if err := ValidateSnapshotAssets(opts.SnapshotPath, state); err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	restored, err := snapshotOptions(opts, state)
	if err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	dir, blocks, iso, err := cloneSnapshotAssets(opts.SnapshotPath, state)
	if err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	restored.BlockSpecs, restored.ISOPath = blocks, iso
	cfg, netCfg, err := build(restored, state)
	if err != nil {
		_ = os.RemoveAll(dir)
		return vmm.Config{}, vmnet.Config{}, err
	}
	// The copies are the running guest's persistent disks, not temporary scratch.
	return cfg, netCfg, nil
}

func (opts Options) ValidateUKIBoot() error {
	if opts.UKIPath != "" && (opts.KernelPath != "" || opts.InitrdPath != "" || opts.FirmwarePath != "" || opts.SnapshotPath != "" || opts.Snapshot != nil) {
		return fmt.Errorf("uki cannot be combined with kernel, initrd, firmware or snapshot")
	}
	return nil
}

func build(opts Options, state *vmm.VMSnapshot) (vmm.Config, vmnet.Config, error) {
	kernel := opts.KernelPath
	if kernel == "" && opts.UKIPath == "" {
		kernel = "bzImage"
	}
	var uki *linux.Loader
	if state == nil && opts.UKIPath != "" {
		image, err := readURL(opts.UKIPath)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		uki, err = linux.ParseUKI(image)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, fmt.Errorf("direct-boot UKI %q: %w", opts.UKIPath, err)
		}
		if opts.Cmdline == "" {
			opts.Cmdline = uki.Cmdline
		}
	}
	cmdline := normalizeConsoleCmdline(opts.Cmdline, opts.SerialConsole)
	if state == nil {
		if port, present := cmdlineValue(cmdline, "ginit.vsock_port"); present {
			parsed, err := strconv.ParseUint(port, 10, 32)
			if err != nil || parsed == 0 {
				return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: invalid ginit.vsock_port %q (must be between 1 and 4294967295)", port)
			}
			if opts.VSOCKPort == 0 {
				opts.VSOCKPort = uint32(parsed)
			}
			if uint32(parsed) != opts.VSOCKPort {
				return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: ginit.vsock_port=%s does not match vsock port %d", port, opts.VSOCKPort)
			}
		} else if opts.VSOCKPort != 0 {
			cmdline += fmt.Sprintf(" ginit.vsock_port=%d", opts.VSOCKPort)
		}
	}
	interfaces := opts.NetworkInterfaces
	if interfaces == nil && (opts.NATMode || opts.TapName != "" || opts.VhostNet || opts.MAC != "" || opts.Switch) {
		interfaces = []virtio.NetworkConfig{{Tap: opts.TapName, NAT: opts.NATMode, Vhost: opts.VhostNet, MAC: opts.MAC, Switch: opts.Switch}}
	}
	var configPort uint32
	var configService virtio.VSockService
	var guestCfg *guestconfig.Config
	if state == nil && opts.GuestConfig != nil {
		var err error
		guestCfg, err = withNATDHCP(opts.GuestConfig, interfaces)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: %w", err)
		}
		service, err := guestconfig.Service(guestCfg)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: %w", err)
		}
		configService = service
		if port, present := cmdlineValue(cmdline, guestconfig.CmdlineKey); present {
			parsed, err := strconv.ParseUint(port, 10, 32)
			if err != nil || parsed == 0 {
				return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: invalid %s %q (must be between 1 and 4294967295)", guestconfig.CmdlineKey, port)
			}
			configPort = uint32(parsed)
		} else {
			configPort = guestconfig.DefaultPort
			cmdline += fmt.Sprintf(" %s=%d", guestconfig.CmdlineKey, configPort)
		}
	}
	var initLogPort uint32
	if state == nil && (opts.VSOCKPort != 0 || configService != nil) && opts.InitLogService != nil {
		if port, present := cmdlineValue(cmdline, "ginit.log_port"); present {
			parsed, err := strconv.ParseUint(port, 10, 32)
			if err != nil || parsed == 0 {
				return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: invalid ginit.log_port %q (must be between 1 and 4294967295)", port)
			}
			initLogPort = uint32(parsed)
		} else {
			initLogPort = DefaultInitLogPort
			cmdline += fmt.Sprintf(" ginit.log_port=%d", initLogPort)
		}
		if initLogPort == configPort {
			return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: ginit.log_port and %s must differ (both %d)", guestconfig.CmdlineKey, configPort)
		}
	}
	if hasNAT(interfaces) {
		if guestCfg != nil {
			// The served configuration carries NAT DHCP, so the legacy
			// cmdline flags would only duplicate it.
			cmdline = stripNATCmdline(cmdline)
		} else {
			cmdline = ensureNATCmdline(cmdline)
		}
	}
	if state != nil {
		cmdline = state.Config.Cmdline
	}
	memMiB := opts.MemMiB
	if memMiB <= 0 {
		memMiB = 1024
	}
	numCPU := opts.NumCPU
	if numCPU <= 0 {
		numCPU = 1
	}
	snapshotKernel := opts.KernelPath
	if snapshotKernel == "" && opts.FirmwarePath == "" {
		snapshotKernel = kernel
	}

	var loader vmm.Loader
	if state != nil {
		// Memory and CPU state replace the boot loader entirely on restore.
	} else if opts.FirmwarePath != "" {
		fw, err := readURL(opts.FirmwarePath)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		loader = &firmware.Loader{Firmware: fw}
	} else if uki != nil {
		uki.Cmdline = cmdline
		loader = uki
	} else {
		bzImage, err := readURL(kernel)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}

		ll := &linux.Loader{Kernel: bzImage, Cmdline: cmdline}
		if opts.InitrdPath != "" {
			initrdBytes, err := readURL(opts.InitrdPath)
			if err != nil {
				return vmm.Config{}, vmnet.Config{}, err
			}
			ll.Initrd = initrdBytes
		}
		loader = ll
	}

	cfg := vmm.Config{
		MemSize:              memMiB << 20,
		MemoryBalancing:      opts.MemoryBalancing,
		NestedVirtualization: opts.NestedVirtualization,
		NumCPU:               numCPU,
		Loader:               loader,
		Snapshot:             state,
		SerialIn:             opts.ConsoleIn,
		SerialOut:            opts.ConsoleOut,
		SnapshotConfig: vmm.SnapshotConfig{
			UID:               opts.UID,
			NetworkUID:        opts.NetworkUID,
			MemSize:           memMiB << 20,
			MemoryBalancing:   opts.MemoryBalancing,
			NumCPU:            numCPU,
			FirmwarePath:      opts.FirmwarePath,
			KernelPath:        snapshotKernel,
			UKIPath:           opts.UKIPath,
			InitrdPath:        opts.InitrdPath,
			ISOPath:           opts.ISOPath,
			Cmdline:           cmdline,
			TapName:           opts.TapName,
			NATMode:           opts.NATMode,
			VhostNet:          opts.VhostNet,
			NetworkInterfaces: cloneNetworkInterfaces(interfaces),
			SerialConsole:     opts.SerialConsole,
			VSOCKCID:          opts.VSOCKCID,
			VSOCKPort:         opts.VSOCKPort,
			BlockSpecs:        append([]string(nil), opts.BlockSpecs...),
		},
	}
	if opts.MemoryBalancing {
		minimum := opts.MemoryMinMiB
		if minimum == 0 {
			minimum = memMiB / 2
			if minimum == 0 {
				minimum = 1
			}
		}
		cfg.MemoryMin = minimum << 20
		cfg.SnapshotConfig.MemoryMin = cfg.MemoryMin
		cfg.Devices = append(cfg.Devices, &virtio.BalloonDevice{})
	}
	if state != nil {
		cfg.MemSize, cfg.NumCPU = state.Config.MemSize, state.Config.NumCPU
		cfg.MemoryBalancing, cfg.MemoryMin = state.Config.MemoryBalancing, state.Config.MemoryMin
		cfg.SnapshotConfig = state.Config
		cfg.SnapshotConfig.NetworkUID = opts.NetworkUID
		cfg.SnapshotConfig.TapName = opts.TapName
		cfg.SnapshotConfig.NetworkInterfaces = cloneNetworkInterfaces(interfaces)
		cfg.SnapshotConfig.BlockSpecs = append([]string(nil), opts.BlockSpecs...)
		cfg.SnapshotConfig.ISOPath = opts.ISOPath
	} else if cfg.SnapshotConfig.NetworkUID == "" {
		cfg.SnapshotConfig.NetworkUID = opts.UID
	}
	// Close private disk handles if a later device/backend fails to build.
	success := false
	defer func() {
		if !success {
			for _, device := range cfg.Devices {
				switch device := device.(type) {
				case *virtio.BlockDevice:
					if storage, ok := device.Storage.(*virtio.FileStorage); state != nil && ok {
						_ = storage.File.Close()
					}
				case *virtio.NetDevice:
					_ = device.Backend.Close()
				case *virtio.VSockDevice:
					_ = device.Backend.Close()
				}
			}
		}
	}()
	if !opts.SerialConsole {
		cfg.SerialIn = nil
		cfg.SerialOut = nil
	}

	for _, s := range opts.BlockSpecs {
		spec, ro := strings.CutSuffix(s, ":ro")
		bd, err := blockDeviceFromSpec(spec, ro)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		bd.IOUring, bd.IOUringQueueDepth = opts.IOUring, opts.IOUringQueueDepth
		cfg.Devices = append(cfg.Devices, bd)
		if opts.OnBlockDevice != nil {
			opts.OnBlockDevice(bd)
		}
	}

	if opts.ISOPath != "" {
		isoSpec := opts.ISOPath
		if state != nil {
			isoSpec = (&url.URL{Scheme: "file", Path: opts.ISOPath}).String()
		}
		isoDev, err := blockDeviceFromSpec(isoSpec, true)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		isoDev.IOUring, isoDev.IOUringQueueDepth = opts.IOUring, opts.IOUringQueueDepth
		cfg.Devices = append(cfg.Devices, isoDev)
		if opts.OnBlockDevice != nil {
			opts.OnBlockDevice(isoDev)
		}
	}

	netCfg, err := vmnet.AttachDevices(&cfg, cfg.SnapshotConfig.NetworkUID, interfaces)
	if err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	if len(interfaces) > 0 {
		cfg.SnapshotConfig.TapName = interfaces[0].Tap
		cfg.SnapshotConfig.NATMode = interfaces[0].NAT
		cfg.SnapshotConfig.VhostNet = interfaces[0].Vhost
	}

	if opts.VSOCKPort != 0 || len(opts.VSOCKForwards) != 0 || configService != nil {
		cid := opts.VSOCKCID
		if cid == 0 {
			cid = 3
		}
		if cid <= 2 {
			return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: virtio-vsock guest CID must be > 2")
		}
		var backend *virtio.VSOCK
		if opts.VSOCKPort != 0 {
			backend, err = virtio.OpenVSOCK(opts.VSOCKPort, opts.VSOCKSocket)
			if err != nil {
				return vmm.Config{}, vmnet.Config{}, err
			}
		}
		forwards, err := ParseVSockForwards(opts.VSOCKForwards)
		if err != nil {
			_ = backend.Close()
			return vmm.Config{}, vmnet.Config{}, err
		}
		var services map[uint32]virtio.VSockService
		if initLogPort != 0 {
			if _, exists := forwards[initLogPort]; exists {
				_ = backend.Close()
				return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: vsock-connect port %d is used for guest init logs; set ginit.log_port to another port", initLogPort)
			}
			services = map[uint32]virtio.VSockService{initLogPort: opts.InitLogService}
		}
		if configService != nil {
			if _, exists := forwards[configPort]; exists {
				_ = backend.Close()
				return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: vsock-connect port %d is used for the guest configuration; set %s to another port", configPort, guestconfig.CmdlineKey)
			}
			if services == nil {
				services = map[uint32]virtio.VSockService{}
			}
			services[configPort] = configService
		}
		cfg.Devices = append(cfg.Devices, &virtio.VSockDevice{GuestCID: cid, Backend: backend, HostForwards: forwards, HostServices: services})
	}

	console := opts.ConsoleIn != nil && opts.ConsoleOut != nil
	if state != nil {
		console = false
		for _, device := range state.DeviceState {
			console = console || device.Type == virtio.ConsoleDeviceID
		}
	}
	if console {
		cfg.Devices = append(cfg.Devices, &virtio.ConsoleDevice{In: opts.ConsoleIn, Out: opts.ConsoleOut})
	}
	if state != nil {
		ordered, err := snapshotDeviceOrder(cfg.Devices, state)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		cfg.Devices = ordered
	}

	success = true
	return cfg, netCfg, nil
}

func hasNAT(interfaces []virtio.NetworkConfig) bool {
	for _, nic := range interfaces {
		if nic.NAT {
			return true
		}
	}
	return false
}

func cloneNetworkInterfaces(interfaces []virtio.NetworkConfig) []virtio.NetworkConfig {
	if interfaces == nil {
		return nil
	}
	return append([]virtio.NetworkConfig{}, interfaces...)
}

func normalizeConsoleCmdline(cmdline string, serialConsole bool) string {
	if cmdline == "" {
		if serialConsole {
			return DefaultSerialConsoleCmdline
		}
		return DefaultVirtioConsoleCmdline
	}
	if serialConsole && cmdline == DefaultVirtioConsoleCmdline {
		return DefaultSerialConsoleCmdline
	}
	return cmdline
}

func hasCmdlineKey(cmdline, key string) bool {
	_, found := cmdlineValue(cmdline, key)
	return found
}

// CmdlinePort returns the vsock port named by key in cmdline, or 0 when it is
// absent or invalid.
func CmdlinePort(cmdline, key string) uint32 {
	value, _ := cmdlineValue(cmdline, key)
	port, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(port)
}

func cmdlineValue(cmdline, key string) (string, bool) {
	for _, field := range strings.Fields(cmdline) {
		if value, ok := strings.CutPrefix(field, key+"="); ok {
			return value, true
		}
	}
	return "", false
}

func readURL(s string) (body []byte, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("kube-vm: read URL %s: %w", s, err)
		}
	}()

	if filepath.IsAbs(s) {
		return os.ReadFile(s)
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}

	switch u.Scheme {
	case "", "file":
		return os.ReadFile(u.Path)
	case "http", "https":
		slog.Info("Downloading boot asset", "url", u.Redacted())
		res, err := http.Get(u.String())
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK {
			defer res.Body.Close()
			return nil, fmt.Errorf("response status %d != %d", res.StatusCode, http.StatusOK)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err == nil {
			slog.Debug("Boot asset downloaded", "url", u.Redacted(), "bytes", len(body))
		}
		return body, err
	default:
		return nil, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
}

func ensureParentDir(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if dir == "." || dir == "" || dir == string(filepath.Separator) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}
	return nil
}

func blockDeviceFromSpec(spec string, readOnly bool) (_ *virtio.BlockDevice, err error) {
	var cowFiles []*os.File
	defer func() {
		if err != nil {
			for _, file := range cowFiles {
				_ = file.Close()
			}
		}
	}()
	u, err := url.Parse(spec)
	if err != nil {
		return nil, fmt.Errorf("kube-vm: parse block device %q: %w", spec, err)
	}

	overlayPath := u.Query().Get("overlay")
	basePath := localBlockPath(u)
	if u.Scheme == "cow" {
		if readOnly {
			return nil, fmt.Errorf("kube-vm: block device %q cannot use copy-on-write mode in read-only mode", spec)
		}
		if overlayPath == "" {
			return nil, fmt.Errorf("kube-vm: block device %q is missing overlay= for cow: storage", spec)
		}
		if basePath == "" {
			return nil, fmt.Errorf("kube-vm: block device %q is missing a base path for cow: storage", spec)
		}
	}
	if overlayPath != "" && readOnly {
		return nil, fmt.Errorf("kube-vm: block device %q cannot use overlay in read-only mode", spec)
	}
	minSize, err := BlockSpecSize(spec)
	if err != nil {
		return nil, fmt.Errorf("kube-vm: block device %q: %w", spec, err)
	}
	if minSize != 0 && overlayPath == "" {
		return nil, fmt.Errorf("kube-vm: block device %q uses size= without a copy-on-write overlay", spec)
	}

	var stg virtio.BlockStorage
	ro := readOnly

	if err := ensureParentDir(basePath); err != nil {
		return nil, err
	}
	if err := ensureParentDir(overlayPath); err != nil {
		return nil, err
	}

	switch u.Scheme {
	case "cow":
		f, err := os.OpenFile(basePath, os.O_RDONLY, 0)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open COW base file %q: %w", basePath, err)
		}
		base := &virtio.FileStorage{File: f}
		cowFiles = append(cowFiles, f)
		overlayFile, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open block overlay %q: %w", overlayPath, err)
		}
		cowFiles = append(cowFiles, overlayFile)
		stg, err = virtio.OpenCOWStorage(base, overlayFile)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open block overlay %q: %w", overlayPath, err)
		}
	case "file", "":
		flags := os.O_RDWR
		if ro || overlayPath != "" {
			flags = os.O_RDONLY
		}
		f, err := os.OpenFile(basePath, flags, 0)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open block file %q: %w", basePath, err)
		}
		base := &virtio.FileStorage{File: f}
		if overlayPath == "" {
			stg = base
			break
		}
		cowFiles = append(cowFiles, f)
		overlayFile, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open block overlay %q: %w", overlayPath, err)
		}
		cowFiles = append(cowFiles, overlayFile)
		stg, err = virtio.OpenCOWStorage(base, overlayFile)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open block overlay %q: %w", overlayPath, err)
		}
	case "http", "https":
		if overlayPath != "" {
			return nil, fmt.Errorf("kube-vm: block device %q uses unsupported overlay query on remote URLs", spec)
		}
		ro = true
		stg = &virtio.HTTPStorage{URL: u.String()}
	case "mem":
		if overlayPath != "" {
			return nil, fmt.Errorf("kube-vm: block device %q uses unsupported overlay query on mem storage", spec)
		}
		sz, err := strconv.ParseInt(u.Opaque, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: parse mem block size %q: %w", u.Opaque, err)
		}
		stg = &virtio.MemStorage{Bytes: make([]byte, sz)}
	default:
		return nil, fmt.Errorf("kube-vm: unsupported block storage scheme %q", u.Scheme)
	}

	if cow, ok := stg.(*virtio.COWStorage); ok && minSize != 0 {
		if err := growCOWToMinimum(cow, minSize); err != nil {
			return nil, fmt.Errorf("kube-vm: block device %q: %w", spec, err)
		}
	}
	size, err := stg.Size()
	if err != nil {
		return nil, fmt.Errorf("kube-vm: block capacity %q: %w", spec, err)
	}
	if size < 0 {
		return nil, fmt.Errorf("kube-vm: negative block capacity for %q", spec)
	}
	device := &virtio.BlockDevice{
		Storage: stg, ReadOnly: ro,
		Metrics: virtio.NewBlockMetrics(spec, uint64(size), ro),
	}
	if _, ok := stg.(*virtio.COWStorage); ok && !ro {
		device.ConfigChange = &virtio.BlockConfigChange{}
	}
	return device, nil
}

// growCOWToMinimum treats a spec's size= as a minimum, so relaunching a VM
// whose overlay was grown further (for example live) keeps the larger size.
func growCOWToMinimum(cow *virtio.COWStorage, size int64) error {
	if base := cow.BaseSize(); size < base {
		return fmt.Errorf("disk size %d is smaller than the base image (%d bytes)", size, base)
	}
	current, err := cow.Size()
	if err != nil {
		return err
	}
	if size <= current {
		return nil
	}
	return cow.Grow(size)
}

func localBlockPath(u *url.URL) string {
	if u == nil {
		return ""
	}
	if u.Path != "" {
		return u.Path
	}
	return u.Opaque
}

// withNATDHCP returns cfg plus a DHCP entry for every NAT NIC it does not
// already configure, so kube-vm-init brings NAT networking up from the served
// document instead of ip=dhcp dhcp=true. NICs are matched by MAC, else by the
// guest name eth<index>.
func withNATDHCP(cfg *guestconfig.Config, interfaces []virtio.NetworkConfig) (*guestconfig.Config, error) {
	out := cfg.Clone()
	var configured []guestconfig.Interface
	if out.Network != nil {
		configured = out.Network.Interfaces
	}
	covered := func(name, mac string) bool {
		for _, iface := range configured {
			if (mac != "" && strings.EqualFold(iface.MAC, mac)) || iface.Name == name {
				return true
			}
		}
		return false
	}
	var added []guestconfig.Interface
	for i, nic := range interfaces {
		name := fmt.Sprintf("eth%d", i)
		if !nic.NAT || covered(name, nic.MAC) {
			continue
		}
		iface := guestconfig.Interface{Mode: guestconfig.ModeDHCP}
		if nic.MAC != "" {
			iface.MAC = nic.MAC
		} else {
			iface.Name = name
		}
		added = append(added, iface)
	}
	if len(added) == 0 {
		return out, nil
	}
	if out.Network == nil {
		out.Network = &guestconfig.Network{}
	}
	out.Network.Interfaces = append(out.Network.Interfaces, added...)
	if err := out.Normalize(); err != nil {
		return nil, err
	}
	return out, nil
}

// stripNATCmdline removes the ip=dhcp and dhcp=true flags ensureNATCmdline
// adds (and saved configurations may still carry).
func stripNATCmdline(cmdline string) string {
	parts := strings.Fields(cmdline)
	kept := parts[:0]
	for _, p := range parts {
		if p != "ip=dhcp" && p != "dhcp=true" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " ")
}

func ensureNATCmdline(cmdline string) string {
	base := strings.TrimSpace(cmdline)
	if base == "" {
		return "ip=dhcp"
	}
	parts := strings.Fields(base)
	fixed := make([]string, 0, len(parts)+1)
	hasIP := false
	hasDHCPFlag := false
	for _, p := range parts {
		if strings.HasPrefix(p, "ip=") {
			fixed = append(fixed, "ip=dhcp")
			hasIP = true
			continue
		}
		if strings.HasPrefix(p, "dhcp=") {
			fixed = append(fixed, "dhcp=true")
			hasDHCPFlag = true
			continue
		}
		if p == "dhcp=true" {
			hasDHCPFlag = true
		}
		fixed = append(fixed, p)
	}
	if !hasIP {
		fixed = append(fixed, "ip=dhcp")
	}
	if !hasDHCPFlag {
		fixed = append(fixed, "dhcp=true")
	}
	return strings.Join(fixed, " ")
}
