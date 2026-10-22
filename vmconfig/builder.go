package vmconfig

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"kube-vm/os/firmware"
	"kube-vm/os/linux"
	"kube-vm/pkg/imageauth"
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
	// RestoreTapName overrides only a saved TAP backend, never the network mode.
	RestoreTapName string
	FirmwarePath   string
	KernelPath     string
	InitrdPath     string
	BlockSpecs     []string
	ISOPath        string
	Cmdline        string
	SerialConsole  bool
	MemMiB         int
	NumCPU         int
	TapName        string
	NATMode        bool
	VhostNet       bool
	VSOCKCID       uint64
	VSOCKPort      uint32
	ConsoleIn      io.Reader
	ConsoleOut     io.Writer
	// OnBlockDevice transfers access to newly opened storage for caller cleanup.
	OnBlockDevice func(*virtio.BlockDevice)
}

const (
	DefaultVirtioConsoleCmdline = "console=hvc0 root=/dev/vda reboot=t"
	DefaultSerialConsoleCmdline = "console=ttyS0 root=/dev/vda reboot=t"
)

// Build creates a vmm.Config and optional network metadata from a normalized options set.
func Build(opts Options) (vmm.Config, vmnet.Config, error) {
	policy, err := imageauth.PolicyFromEnv()
	if err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}
	if policy.Required && !policy.AllowSnapshots && (opts.Snapshot != nil || opts.SnapshotPath != "") {
		return vmm.Config{}, vmnet.Config{}, fmt.Errorf("signature policy rejects snapshot restore; snapshots require separate operator trust")
	}
	state := opts.Snapshot
	if state == nil && opts.SnapshotPath != "" {
		var err error
		state, err = vmm.ReadSnapshot(opts.SnapshotPath)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
	}
	if state == nil {
		return build(opts, nil)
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

func build(opts Options, state *vmm.VMSnapshot) (vmm.Config, vmnet.Config, error) {
	kernel := opts.KernelPath
	if kernel == "" {
		kernel = "bzImage"
	}
	cmdline := normalizeConsoleCmdline(opts.Cmdline, opts.SerialConsole)
	if opts.NATMode {
		cmdline = ensureNATCmdline(cmdline)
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
		MemSize:   memMiB << 20,
		NumCPU:    numCPU,
		Loader:    loader,
		Snapshot:  state,
		SerialIn:  opts.ConsoleIn,
		SerialOut: opts.ConsoleOut,
		SnapshotConfig: vmm.SnapshotConfig{
			UID:           opts.UID,
			NetworkUID:    opts.NetworkUID,
			MemSize:       memMiB << 20,
			NumCPU:        numCPU,
			FirmwarePath:  opts.FirmwarePath,
			KernelPath:    snapshotKernel,
			InitrdPath:    opts.InitrdPath,
			ISOPath:       opts.ISOPath,
			Cmdline:       cmdline,
			TapName:       opts.TapName,
			NATMode:       opts.NATMode,
			VhostNet:      opts.VhostNet,
			SerialConsole: opts.SerialConsole,
			VSOCKCID:      opts.VSOCKCID,
			VSOCKPort:     opts.VSOCKPort,
			BlockSpecs:    append([]string(nil), opts.BlockSpecs...),
		},
	}
	if state != nil {
		cfg.MemSize, cfg.NumCPU = state.Config.MemSize, state.Config.NumCPU
		cfg.SnapshotConfig = state.Config
		cfg.SnapshotConfig.NetworkUID = opts.NetworkUID
		cfg.SnapshotConfig.TapName = opts.TapName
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
					if storage, ok := device.Storage.(*virtio.FileStorage); ok {
						_ = storage.File.Close()
					}
					if storage, ok := device.Storage.(*virtio.COWStorage); ok {
						_ = storage.Overlay.Close()
						if base, ok := storage.Base.(*virtio.FileStorage); ok {
							_ = base.File.Close()
						}
					}
				case *virtio.NetDevice:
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
		bd, err := buildBlockDevice(spec, ro, state != nil)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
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
		isoDev, err := buildBlockDevice(isoSpec, true, state != nil)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		cfg.Devices = append(cfg.Devices, isoDev)
		if opts.OnBlockDevice != nil {
			opts.OnBlockDevice(isoDev)
		}
	}

	netCfg, err := vmnet.AttachDevice(&cfg, cfg.SnapshotConfig.NetworkUID, opts.TapName, opts.NATMode, opts.VhostNet)
	if err != nil {
		return vmm.Config{}, vmnet.Config{}, err
	}

	if opts.VSOCKPort != 0 {
		cid := opts.VSOCKCID
		if cid == 0 {
			cid = 3
		}
		if cid <= 2 {
			return vmm.Config{}, vmnet.Config{}, fmt.Errorf("kube-vm: virtio-vsock guest CID must be > 2")
		}
		backend, err := virtio.OpenVSOCK(opts.VSOCKPort)
		if err != nil {
			return vmm.Config{}, vmnet.Config{}, err
		}
		cfg.Devices = append(cfg.Devices, &virtio.VSockDevice{GuestCID: cid, Backend: backend})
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

func readURL(s string) (body []byte, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("kube-vm: read URL %s: %w", s, err)
		}
	}()

	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}

	switch u.Scheme {
	case "", "file":
		return os.ReadFile(u.Path)
	case "http", "https":
		res, err := http.Get(u.String())
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK {
			defer res.Body.Close()
			return nil, fmt.Errorf("response status %d != %d", res.StatusCode, http.StatusOK)
		}
		defer res.Body.Close()
		return io.ReadAll(res.Body)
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
	return buildBlockDevice(spec, readOnly, false)
}

func buildBlockDevice(spec string, readOnly, trustedSnapshot bool) (_ *virtio.BlockDevice, err error) {
	policy, err := imageauth.PolicyFromEnv()
	if err != nil {
		return nil, err
	}
	if trustedSnapshot {
		if policy.Required && !policy.AllowSnapshots {
			return nil, fmt.Errorf("snapshot storage requires separate operator trust")
		}
		policy.Required = false
	}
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
		if encoded := u.Query().Get("base"); encoded != "" {
			baseURL, parseErr := url.Parse(encoded)
			if parseErr != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" || baseURL.Fragment != "" {
				return nil, fmt.Errorf("invalid canonical remote COW base")
			}
			basePath = encoded
		} else if strings.HasPrefix(basePath, "http://") || strings.HasPrefix(basePath, "https://") {
			// Compatibility for cow:https://host/image?query&overlay=path.
			// Retain the exact encoded base query, removing only overlay fields.
			var query []string
			for _, field := range strings.Split(u.RawQuery, "&") {
				key, _, _ := strings.Cut(field, "=")
				key, decodeErr := url.QueryUnescape(key)
				if decodeErr != nil {
					return nil, fmt.Errorf("invalid remote COW query")
				}
				if key != "overlay" && field != "" {
					query = append(query, field)
				}
			}
			if len(query) > 0 {
				basePath += "?" + strings.Join(query, "&")
			}
		}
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

	var stg virtio.BlockStorage
	ro := readOnly
	if policy.Required && (u.Scheme == "mem" || ((u.Scheme == "" || u.Scheme == "file") && !ro && overlayPath == "")) {
		return nil, fmt.Errorf("signature policy requires an immutable image: use a signed read-only base with a CoW overlay")
	}
	openBase := func(path string, flags int) (*virtio.FileStorage, error) {
		if flags == os.O_RDWR && !policy.Required {
			for _, suffix := range []string{imageauth.ManifestSuffix, imageauth.SignatureSuffix} {
				if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
					if err != nil {
						return nil, fmt.Errorf("inspect writable image sidecar: %w", err)
					}
					return nil, fmt.Errorf("signed or partially signed image cannot be attached writable; use CoW or read-only storage")
				}
			}
			f, err := os.OpenFile(path, flags, 0)
			return &virtio.FileStorage{File: f}, err
		}
		f, digest, verified, err := imageauth.Open(path, policy)
		if err != nil {
			return nil, err
		}
		cowFiles = append(cowFiles, f)
		base := &virtio.FileStorage{File: f}
		if verified {
			base.AuthenticatedDigest = &digest
			base.LegacyOverlayAllowed = !policy.Required
		}
		return base, nil
	}

	baseURL, parseErr := url.Parse(basePath)
	if parseErr != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") {
		if err := ensureParentDir(basePath); err != nil {
			return nil, err
		}
	}
	if err := ensureParentDir(overlayPath); err != nil {
		return nil, err
	}

	switch u.Scheme {
	case "cow":
		base, err := openBase(basePath, os.O_RDONLY)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open COW base file %q: %w", basePath, err)
		}
		overlayFile, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o600)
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
		base, err := openBase(basePath, flags)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: open block file %q: %w", basePath, err)
		}
		if overlayPath == "" {
			stg = base
			if flags == os.O_RDWR {
				cowFiles = append(cowFiles, base.File)
			}
			break
		}
		overlayFile, err := os.OpenFile(overlayPath, os.O_CREATE|os.O_RDWR, 0o600)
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
		if policy.Required {
			base, err := openBase(u.String(), os.O_RDONLY)
			if err != nil {
				return nil, err
			}
			stg = base
		} else {
			stg = &virtio.HTTPStorage{URL: u.String()}
		}
	case "mem":
		if overlayPath != "" {
			return nil, fmt.Errorf("kube-vm: block device %q uses unsupported overlay query on mem storage", spec)
		}
		sz, err := strconv.ParseInt(u.Opaque, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("kube-vm: parse mem block size %q: %w", u.Opaque, err)
		}
		if sz < 0 {
			return nil, fmt.Errorf("negative mem block size")
		}
		stg = &virtio.MemStorage{Bytes: make([]byte, sz)}
	default:
		return nil, fmt.Errorf("kube-vm: unsupported block storage scheme %q", u.Scheme)
	}

	size, err := stg.Size()
	if err != nil {
		return nil, fmt.Errorf("kube-vm: block capacity %q: %w", spec, err)
	}
	if size < 0 {
		return nil, fmt.Errorf("kube-vm: negative block capacity for %q", spec)
	}
	return &virtio.BlockDevice{
		Storage: stg, ReadOnly: ro,
		Metrics: virtio.NewBlockMetrics(spec, uint64(size), ro),
	}, nil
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
