package kubevm

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
	"kube-vm/control"
	"kube-vm/hoststats"
	"kube-vm/pkg/agentic"
	"kube-vm/pkg/agentic/egress"
	"kube-vm/pkg/automation"
	"kube-vm/pkg/diskimage"
	"kube-vm/pkg/guestconfig"
	"kube-vm/pkg/guestlog"
	"kube-vm/pkg/memorycrypt"
	"kube-vm/switchclient"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
	"kube-vm/vmnet"
	"kube-vm/webui"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

type Options struct {
	MemSize              int
	MemoryBalancing      bool
	MemoryMinMiB         int
	NestedVirtualization bool
	NumCPU               int
	FirmwarePath         string
	KernelPath           string
	InitrdPath           string
	ISOPath              string
	IOUring              bool
	IOUringQueueDepth    int
	Cmdline              string
	SerialConsole        bool
	TapName              string
	MAC                  string
	NATMode              bool
	VhostNet             bool
	VSOCKCID             uint64
	VSOCKPort            uint32
	VSOCKForwards        []string
	GuestConfig          *guestconfig.Config
	SocketPath           string
	WebHost              string
	WebPort              int
	WebToken             string
	ServerMode           bool
	BlockSpecs           []string
	SnapshotPath         string
	BuilderSocket        string
	SwitchSocket         string
	TLSCert              string
	TLSKey               string
	DataDir              string
	VMDir                string
	ImageDir             string
	LegacyImageDir       string
	SnapshotDir          string
	MemoryKeyDir         string
	NoEncryption         bool // plaintext snapshot input for standalone restore only
}

func DefaultOptions() Options {
	return Options{
		MemSize:           1024,
		NumCPU:            1,
		KernelPath:        "bzImage",
		Cmdline:           "console=hvc0 root=/dev/vda reboot=t",
		SocketPath:        protocol.DefaultControlSocket,
		WebHost:           "127.0.0.1",
		ServerMode:        false,
		IOUringQueueDepth: vmconfig.DefaultIOUringQueueDepth,
		MemoryKeyDir:      "/var/lib/kube-vm/keys",
	}
}

func savedConfigsPath(opts Options) string {
	if opts.VMDir != "" {
		return filepath.Join(opts.VMDir, "saved-configs.json")
	}
	return filepath.Join(filepath.Dir(opts.SocketPath), "saved-configs.json")
}

func generateVMSSHKeyPair() (string, string, error) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", fmt.Errorf("generate VM SSH private key: %w", err)
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})
	publicKey, err := ssh.NewPublicKey(&privateKey.PublicKey)
	if err != nil {
		return "", "", fmt.Errorf("generate VM SSH public key: %w", err)
	}
	return string(privatePEM), string(ssh.MarshalAuthorizedKey(publicKey)), nil
}

func Run(ctx context.Context, opts Options) error {
	if opts.NoEncryption && (opts.SnapshotPath == "" || opts.ServerMode) {
		return errors.New("no_encryption requires standalone snapshot restore")
	}
	memoryPayload := map[string]any{"mem": opts.MemSize, "memory_balancing": opts.MemoryBalancing}
	if opts.MemoryMinMiB != 0 {
		memoryPayload["memory_min"] = opts.MemoryMinMiB
	}
	_, memoryMinimum, err := control.ParseMemoryOptions(memoryPayload)
	if err != nil {
		return err
	}
	if opts.MemoryBalancing {
		opts.MemoryMinMiB = memoryMinimum
	}
	if len(opts.VSOCKForwards) > 0 && opts.ServerMode {
		return errors.New("vsock host forwards require local mode")
	}
	if _, err := vmconfig.ParseVSockForwards(opts.VSOCKForwards); err != nil {
		return err
	}
	if opts.GuestConfig != nil && (opts.ServerMode || opts.SnapshotPath != "") {
		return errors.New("guest configuration requires local mode without a snapshot")
	}
	if err := vmconfig.ValidateIOUringOptions(opts.IOUring, opts.IOUringQueueDepth); err != nil {
		return err
	}
	if _, err := sharedconfig.ServerTLS(opts.TLSCert, opts.TLSKey); err != nil {
		return err
	}
	if err := vmconfig.ConfigureStorage(opts.VMDir, opts.ImageDir, opts.SnapshotDir, opts.LegacyImageDir); err != nil {
		return err
	}
	if opts.NATMode && opts.TapName != "" {
		return fmt.Errorf("-nat and -tap are mutually exclusive")
	}
	if opts.VhostNet && opts.TapName == "" {
		return fmt.Errorf("-vhost-net requires -tap")
	}
	if opts.VhostNet && opts.NATMode {
		return fmt.Errorf("-vhost-net cannot be used with -nat")
	}
	if opts.MAC != "" {
		if _, err := virtio.ParseMAC(opts.MAC); err != nil {
			return err
		}
		if opts.TapName == "" && !opts.NATMode {
			return errors.New("-mac requires -tap or -nat")
		}
	}

	// The key manager is process-global and can be configured only once, so
	// configure it after validation to keep rejected launches side-effect free.
	if opts.MemoryKeyDir != "" {
		if err := memorycrypt.Default.Configure(opts.MemoryKeyDir); err != nil {
			return fmt.Errorf("memory encryption: %w", err)
		}
	}

	if !opts.ServerMode {
		return runLocalVM(ctx, opts)
	}

	bootCatalog, err := vmconfig.OpenBootCatalog(opts.DataDir)
	if err != nil {
		return fmt.Errorf("initialize boot directories: %w", err)
	}
	server := &vmServer{
		ctx:          ctx,
		socketPath:   opts.SocketPath,
		switchSocket: opts.SwitchSocket,
		configsPath:  savedConfigsPath(opts),
		inventoryDir: filepath.Join(vmconfig.VMDirectory(), ".instances"),
		startedAt:    time.Now(),
	}
	if err := server.loadInstances(); err != nil {
		return fmt.Errorf("load VM inventory: %w", err)
	}
	server.defaultStart = map[string]any{
		"mem":                   opts.MemSize,
		"memory_balancing":      opts.MemoryBalancing,
		"nested_virtualization": opts.NestedVirtualization,
		"cpu":                   opts.NumCPU,
		"firmware":              opts.FirmwarePath,
		"kernel":                opts.KernelPath,
		"initrd":                opts.InitrdPath,
		"iso":                   opts.ISOPath,
		"cmdline":               opts.Cmdline,
		"serial_console":        opts.SerialConsole,
		"tap":                   opts.TapName,
		"mac":                   opts.MAC,
		"nat":                   opts.NATMode,
		"vhost":                 opts.VhostNet,
		"io_uring_block":        opts.IOUring,
		"io_uring_queue_depth":  opts.IOUringQueueDepth,
		"vsock":                 opts.VSOCKPort,
		"vsock-cid":             opts.VSOCKCID,
	}
	if opts.MemoryMinMiB != 0 {
		server.defaultStart["memory_min"] = opts.MemoryMinMiB
	}
	if len(opts.BlockSpecs) > 0 {
		server.defaultStart["block"] = append([]string(nil), opts.BlockSpecs...)
	}
	server.startAgentic()
	if server.agentic != nil {
		defer server.agentic.Close()
	}
	var automations *automation.Manager
	if opts.WebPort > 0 {
		var err error
		automations, err = automation.New(ctx, filepath.Join(filepath.Dir(server.configsPath), "automations.json"), automation.Backend{
			Templates: server.defaultConfigs,
			Start:     server.Start,
			Examine:   server.Examine,
		})
		if err != nil {
			return fmt.Errorf("automation store: %w", err)
		}
	}
	go func() {
		if err := control.Serve(ctx, opts.SocketPath, server); err != nil {
			slog.Error("Control server stopped", "socket", opts.SocketPath, "error", err)
		}
	}()
	go server.balanceMemory(ctx)

	if opts.WebPort > 0 {
		addr := net.JoinHostPort(opts.WebHost, strconv.Itoa(opts.WebPort))
		go func() {
			scheme := "http"
			if opts.TLSCert != "" {
				scheme = "https"
			}
			slog.Info("Web frontend listening", "url", scheme+"://"+addr)
			svc := webui.Service{
				Automations: automations,
				Agentic:     server.agentic,
				TLSCert:     opts.TLSCert, TLSKey: opts.TLSKey,
				BuilderSocket: opts.BuilderSocket,
				SwitchEnabled: opts.SwitchSocket != "" && opts.WebToken != "",
				ListSwitchPorts: func(ctx context.Context) ([]switchclient.Port, error) {
					return switchclient.List(ctx, opts.SwitchSocket)
				},
				SetSwitchPort:       server.setSwitchPort,
				Start:               server.Start,
				Stop:                server.Shutdown,
				Pause:               server.Pause,
				PauseWithOptions:    server.PauseWithOptions,
				Resume:              server.Resume,
				SetActivityTimeout:  server.SetActivityTimeout,
				SetActivityOptions:  server.SetActivityOptions,
				ResizeDisk:          server.ResizeDisk,
				Save:                server.Save,
				Restore:             server.Restore,
				SaveWithOptions:     server.SaveWithOptions,
				RestoreWithOptions:  server.RestoreWithOptions,
				CheckVM:             server.Connect,
				ListVMs:             func() any { return server.vmStats() },
				DaemonStats:         func() any { return server.daemonStats() },
				DefaultStartPayload: server.defaultStartPayload,
				GlobalConfigs:       server.defaultConfigs,
				BaseDisksWithError:  server.listBaseDisks,
				BootArtifacts:       bootCatalog.List,
				SaveConfig:          server.saveConfig,
				PromoteConfig:       server.PromoteConfig,
				DeleteConfig:        server.deleteConfig,
				Delete:              server.Delete,
				ConsoleSocket:       server.consoleSocket,
				InitLogs:            server.InitLogs,
				GuestIP: func(uid string) (string, error) {
					vm, err := server.Examine(uid)
					if err != nil {
						return "", err
					}
					if !vm.NAT || vm.NATGuestIP == "" || (vm.State != "running" && vm.State != "idle") {
						return "", fmt.Errorf("VM %q needs a running NAT guest address for browser port access", uid)
					}
					return vm.NATGuestIP, nil
				},
			}
			if err := webui.Serve(ctx, addr, svc, opts.WebToken); err != nil {
				slog.Error("Web frontend stopped", "addr", addr, "error", err)
			}
		}()
	}

	slog.Info("kube-vm server ready", "socket", opts.SocketPath, "web_port", opts.WebPort, "switch_socket", opts.SwitchSocket)
	<-ctx.Done()
	slog.Info("kube-vm server shutting down; stopping VMs")
	server.stopVMs()
	slog.Info("kube-vm server stopped")
	return nil
}

func (server *vmServer) stopVMs() {
	// Close admission before Wait: a start may own a NAT backend before
	// its controller appears in vms.
	server.mu.Lock()
	server.stopping = true
	server.mu.Unlock()
	server.starts.Wait()
	server.mu.Lock()
	vms := make([]*vmController, 0, len(server.vms))
	for _, vm := range server.vms {
		vms = append(vms, vm)
	}
	server.mu.Unlock()
	for _, vm := range vms {
		if vm != nil {
			if err := vm.Shutdown(); err != nil && !errors.Is(err, vmm.ErrVMClosed) {
				vm.logger().Error("VM shutdown failed during server stop", "error", err)
			}
			// A racing finishRun/stop may already own the teardown.
			vm.mu.Lock()
			done := vm.shutdownDone
			vm.mu.Unlock()
			if done != nil {
				<-done
			}
			if vm.runDone != nil {
				<-vm.runDone
			}
		}
	}
}

func newVMWithNetwork(cfg vmm.Config) (*vmm.VM, error) {
	vm, err := vmm.New(cfg)
	if err != nil {
		// Build already opened all TAPs and installed NAT rules, even if
		// New failed before a device handler could take ownership.
		for _, dev := range cfg.Devices {
			if nic, ok := dev.(*virtio.NetDevice); ok {
				err = errors.Join(err, nic.Backend.Close())
			}
		}
	}
	return vm, err
}

func runLocalVM(ctx context.Context, opts Options) error {
	cfg, netCfg, err := vmconfig.Build(vmconfig.Options{
		UID:                  "local",
		SnapshotPath:         opts.SnapshotPath,
		NoEncryption:         opts.NoEncryption,
		FirmwarePath:         opts.FirmwarePath,
		KernelPath:           opts.KernelPath,
		InitrdPath:           opts.InitrdPath,
		BlockSpecs:           append([]string(nil), opts.BlockSpecs...),
		ISOPath:              opts.ISOPath,
		IOUring:              opts.IOUring,
		IOUringQueueDepth:    opts.IOUringQueueDepth,
		Cmdline:              opts.Cmdline,
		SerialConsole:        opts.SerialConsole,
		MemMiB:               opts.MemSize,
		MemoryBalancing:      opts.MemoryBalancing,
		MemoryMinMiB:         opts.MemoryMinMiB,
		NestedVirtualization: opts.NestedVirtualization,
		NumCPU:               opts.NumCPU,
		TapName:              opts.TapName,
		MAC:                  opts.MAC,
		NATMode:              opts.NATMode,
		VhostNet:             opts.VhostNet,
		VSOCKCID:             opts.VSOCKCID,
		VSOCKPort:            opts.VSOCKPort,
		VSOCKForwards:        opts.VSOCKForwards,
		VSOCKSocket:          vmconfig.VSockSocketPath(opts.SocketPath, "standalone"),
		GuestConfig:          opts.GuestConfig,
		ConsoleIn:            os.Stdin,
		ConsoleOut:           os.Stdout,
	})
	if err != nil {
		return err
	}
	log := vmLogger("local")

	cfg.Logger = log
	m, err := newVMWithNetwork(cfg)
	if err != nil {
		return err
	}
	defer func() {
		if err := m.Close(); err != nil {
			log.Error("VM cleanup failed", "error", err)
		}
	}()
	if server := localMemoryBalancer(m, cfg); server != nil {
		balanceCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go server.balanceMemory(balanceCtx)
	}

	if term.IsTerminal(int(os.Stdin.Fd())) {
		old, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			return err
		}
		defer term.Restore(int(os.Stdin.Fd()), old)
	}

	log.Info("VM started", "cpus", cfg.NumCPU, "mem_mib", cfg.MemSize>>20, "snapshot", opts.SnapshotPath, "tap", netCfg.TapName, "guest_ip", netCfg.NATGuestIP)
	err = m.Run(ctx)
	if errors.Is(err, context.Canceled) {
		log.Info("VM stopped")
		return nil
	}
	if err != nil {
		log.Error("VM exited with error", "error", err)
	} else {
		log.Info("VM stopped")
	}
	return err
}

type vmServer struct {
	mu            sync.Mutex
	ctx           context.Context
	socketPath    string
	switchSocket  string
	configsPath   string
	inventoryDir  string
	startedAt     time.Time
	defaultStart  map[string]any
	vms           map[string]*vmController
	starting      map[string]bool
	starts        sync.WaitGroup
	stopping      bool
	provisionDisk provisionFunc
	provisionSSH  provisionSSHFunc
	agentic       *agentic.Manager
	agenticErr    error
}

// vmLogger returns the structured logger used for events about one VM.
func vmLogger(uid string) *slog.Logger {
	return slog.With("vm", uid)
}

func (s *vmServer) Status(uid string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if uid == "" {
		state := "stopped"
		for _, vm := range s.vms {
			if vm == nil {
				continue
			}
			switch vm.Status() {
			case "running":
				return "running"
			case "idle":
				state = "idle"
			case "paused":
				if state == "stopped" {
					state = "paused"
				}
			}
		}
		return state
	}
	if vm := s.vms[uid]; vm != nil {
		return vm.Status()
	}
	return "stopped"
}

func (s *vmServer) List() []control.VMSummary {
	s.mu.Lock()
	vms := make([]*vmController, 0, len(s.vms))
	for _, vm := range s.vms {
		if vm != nil {
			vms = append(vms, vm)
		}
	}
	s.mu.Unlock()

	now := time.Now()
	summaries := make([]control.VMSummary, 0, len(vms))
	for _, vm := range vms {
		snap := vm.snapshot(now)
		summaries = append(summaries, control.VMSummary{
			MemoryBalloon: snap.MemoryBalloon,
			UID:           snap.UID,
			State:         snap.State,
			IPAddress:     snap.NATGuestIP,
			UptimeSec:     snap.UptimeSec,
			BaseDisk:      baseDiskFromBlockSpecs(snap.Block),
		})
	}
	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].UID < summaries[j].UID
	})
	return summaries
}

// Prefer an overlay's base image; otherwise report the first file-backed disk.
func baseDiskFromBlockSpecs(blocks []string) string {
	var fallback string
	for _, spec := range blocks {
		u, err := url.Parse(strings.TrimSpace(spec))
		if err != nil {
			continue
		}
		path := u.Path
		if path == "" {
			path = u.Opaque
		}
		if u.Scheme == "cow" || u.Query().Get("overlay") != "" {
			if path != "" {
				return path
			}
		}
		if fallback == "" {
			switch u.Scheme {
			case "", "file":
				fallback = path
			case "http", "https":
				fallback = u.Redacted()
			}
		}
	}
	return fallback
}

func (s *vmServer) Examine(uid string) (control.VMDetails, error) {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil {
		return control.VMDetails{}, errors.New("vm: instance is not running")
	}
	return vmDetailsFromSnapshot(vm.snapshot(time.Now())), nil
}

// InitLogs returns kube-vm-init records the guest sent over vsock with a
// sequence number greater than after. Records from stopped VMs remain
// available until the UID is started again or deleted.
func (s *vmServer) InitLogs(uid string, after uint64) (guestlog.Snapshot, error) {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil {
		return guestlog.Snapshot{}, errors.New("vm: instance not found")
	}
	return vm.initLogs.Snapshot(after), nil
}

func networkInterfaces(payload map[string]any) ([]virtio.NetworkConfig, error) {
	raw, exists := payload["nics"]
	if !exists {
		return nil, nil
	}
	rows, ok := raw.([]any)
	if !ok {
		return nil, errors.New("vm: nics must be an array")
	}
	interfaces := make([]virtio.NetworkConfig, 0, len(rows))
	seenTAPs := make(map[string]bool)
	for i, row := range rows {
		values, ok := row.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("vm: nic %d must be an object", i+1)
		}
		var nic virtio.NetworkConfig
		if tap, exists := values["tap"]; exists {
			nic.Tap, ok = tap.(string)
			if !ok {
				return nil, fmt.Errorf("vm: nic %d tap must be a string", i+1)
			}
			nic.Tap = strings.TrimSpace(nic.Tap)
		}
		if nat, exists := values["nat"]; exists {
			nic.NAT, ok = nat.(bool)
			if !ok {
				return nil, fmt.Errorf("vm: nic %d nat must be a boolean", i+1)
			}
		}
		if vhost, exists := values["vhost"]; exists {
			nic.Vhost, ok = vhost.(bool)
			if !ok {
				return nil, fmt.Errorf("vm: nic %d vhost must be a boolean", i+1)
			}
		}
		if mac, exists := values["mac"]; exists {
			nic.MAC, ok = mac.(string)
			if !ok {
				return nil, fmt.Errorf("vm: nic %d mac must be a string", i+1)
			}
			parsed, err := virtio.ParseMAC(nic.MAC)
			if err != nil {
				return nil, fmt.Errorf("vm: nic %d: %w", i+1, err)
			}
			if parsed != nil {
				nic.MAC = parsed.String()
			}
		}
		if selected, exists := values["switch"]; exists {
			nic.Switch, ok = selected.(bool)
			if !ok {
				return nil, fmt.Errorf("vm: nic %d switch must be a boolean", i+1)
			}
		}
		if nic.NAT && nic.Tap != "" || nic.Vhost && nic.Tap == "" {
			return nil, fmt.Errorf("vm: nic %d requires either NAT or TAP (vhost requires TAP)", i+1)
		}
		if nic.Tap != "" && seenTAPs[nic.Tap] {
			return nil, fmt.Errorf("vm: nic %d duplicates TAP %q", i+1, nic.Tap)
		}
		seenTAPs[nic.Tap] = true
		interfaces = append(interfaces, nic)
	}
	return interfaces, nil
}

func (s *vmServer) Start(uid string, payload map[string]any) (string, error) {
	restart := uid != "" && uidOnlyPayload(payload)
	if uid == "" {
		uid = generateUID()
	}
	if err := vmconfig.ValidateStorageUID(uid); err != nil {
		return "", err
	}
	release, err := s.reserveStart(uid)
	if err != nil {
		return "", err
	}
	defer release()
	var previous *vmController
	if restart {
		s.mu.Lock()
		previous = s.vms[uid]
		s.mu.Unlock()
		if previous == nil {
			return "", fmt.Errorf("vm: unknown uid %q; supply boot options to create a VM", uid)
		}
		previous.mu.Lock()
		payload, err = cloneStartPayload(previous.startPayload)
		if err == nil && len(payload) != 0 {
			payload["block"] = append([]string(nil), previous.block...)
			payload["activity_timeout"] = previous.activityTimeout.String()
			payload["activity_disk_timeout"] = previous.activityDiskTimeout.String()
			payload["wake_on_network"] = previous.activityWakeOnNetwork
		}
		previous.mu.Unlock()
		if err != nil {
			return "", err
		}
		if len(payload) == 0 {
			return "", errors.New("vm: no saved boot configuration for this VM")
		}
	}
	return s.startVM(uid, payload, previous)
}

func (s *vmServer) startVM(uid string, payload map[string]any, previous *vmController) (string, error) {
	uki, ok := payload["uki"].(string)
	if _, present := payload["uki"]; present && !ok {
		return "", errors.New("vm: uki must be a path string")
	}
	boot := vmconfig.Options{
		UKIPath: uki, KernelPath: asString(payload, "kernel", ""), InitrdPath: asString(payload, "initrd", ""),
		FirmwarePath: asString(payload, "firmware", ""), SnapshotPath: asString(payload, "snapshot", ""),
	}
	if err := boot.ValidateUKIBoot(); err != nil {
		return "", err
	}
	snapshotOptions, err := control.ParseSnapshotOptions(payload)
	if err != nil {
		return "", err
	}
	if snapshotOptions.NoEncryption && asString(payload, "snapshot", "") == "" {
		return "", errors.New("no_encryption requires a snapshot restore")
	}
	memoryBalancing, memoryMinimum, err := control.ParseMemoryOptions(payload)
	if err != nil {
		return "", err
	}
	nestedVirtualization, err := control.ParseNestedVirtualization(payload)
	if err != nil {
		return "", err
	}
	activityOptions, err := control.ParseActivityOptions(payload)
	if err != nil {
		return "", err
	}
	interfaces, err := networkInterfaces(payload)
	if err != nil {
		return "", err
	}
	if interfaces == nil {
		if value, exists := payload["mac"]; exists {
			mac, ok := value.(string)
			if !ok {
				return "", errors.New("vm: mac must be a string")
			}
			if _, err := virtio.ParseMAC(mac); err != nil {
				return "", fmt.Errorf("vm: %w", err)
			}
		}
		if value, exists := payload["switch"]; exists {
			if _, ok := value.(bool); !ok {
				return "", errors.New("vm: switch must be a boolean")
			}
		}
	}
	ioUring, ioUringDepth, err := control.ParseIOUringOptions(payload)
	if err != nil {
		return "", err
	}
	diskSize, err := vmconfig.DiskSizeOption(payload)
	if err != nil {
		return "", fmt.Errorf("vm: %w", err)
	}
	if diskSize != 0 && asString(payload, "snapshot", "") != "" {
		return "", errors.New("vm: disk_size is not supported with snapshot restores")
	}
	sizeBaseDisk := strings.TrimSpace(asString(payload, "base_disk", ""))
	entries, err := diskimage.ParseEntries(payload["provision"])
	if err != nil {
		return "", errors.New("vm: invalid provisioning entries")
	}
	if value, exists := payload["ssh_access"]; exists && value == nil {
		return "", errors.New("vm: ssh_access must be an object")
	}
	sshAccess, err := diskimage.ParseSSHAccess(payload["ssh_access"])
	if err != nil {
		return "", errors.New("vm: invalid ssh_access request")
	}
	egressPolicy, err := parseEgressPolicy(payload)
	if err != nil {
		return "", err
	}
	guestConfig, err := guestconfig.FromPayload(payload["guest_config"])
	if err != nil {
		return "", fmt.Errorf("vm: %w", err)
	}
	if guestConfig != nil && asString(payload, "snapshot", "") != "" {
		return "", errors.New("vm: guest_config is not supported with snapshot restores")
	}
	payload = withoutProvision(payload)
	// Delete from the copy: callers such as agentic sessions reuse payloads.
	delete(payload, "guest_config")
	delete(payload, "egress")
	if err := normalizeCOWPayload(payload); err != nil {
		return "", err
	}
	provisioned := len(entries) > 0 || sshAccess != nil
	if provisioned {
		if err := vmconfig.ValidateStorageUID(uid); err != nil {
			return "", errors.New("vm: provisioning requires a safe VM uid")
		}
	}
	if provisioned && asString(payload, "snapshot", "") != "" {
		return "", errors.New("vm: provisioning is not supported with snapshots")
	}
	cleanupOverlay := func() {}
	started := false
	defer func() {
		if !started {
			cleanupOverlay()
		}
	}()
	log := vmLogger(uid)
	log.Debug("VM start requested", "payload_keys", sortedPayloadKeys(payload))
	var privateKeyPEM, publicKeyPEM, sshUser string
	if sshAccess != nil {
		privateKeyPEM, publicKeyPEM, err = generateVMSSHKeyPair()
		if err != nil {
			return "", err
		}
	}
	autoCOW, err := vmconfig.AutoCOWEnabled(payload)
	if err != nil {
		return "", err
	}
	cleanupAutoCOW := func() {}
	if autoCOW {
		var blocks []string
		blocks, cleanupAutoCOW, err = vmconfig.PrepareAutoCOW(uid, asStringSlice(payload, "block"), provisioned)
		if err != nil {
			return "", err
		}
		log.Debug("Prepared copy-on-write overlays", "block", blocks)
		payload["block"] = blocks
		cleanupOverlay = cleanupAutoCOW
	}
	if provisioned {
		provision := s.provisionDisk
		if provision == nil {
			provision = diskimage.Provision
		}
		if sshAccess != nil {
			provisionSSH := s.provisionSSH
			if provisionSSH == nil {
				provisionSSH = diskimage.ProvisionWithSSH
			}
			provision = func(base, overlay string, entries []diskimage.Entry) error {
				var err error
				sshUser, err = provisionSSH(base, overlay, entries, *sshAccess, publicKeyPEM)
				return err
			}
		}
		var cleanupProvision func()
		cleanupProvision, err = prepareProvisioningStorage(uid, payload, entries, provision, true)
		if err != nil {
			log.Error("VM disk provisioning failed", "error", err)
			return "", err
		}
		log.Info("VM disk provisioned", "entries", len(entries), "ssh_access", sshAccess != nil)
		cleanupOverlay = func() {
			cleanupProvision()
			cleanupAutoCOW()
		}
		entries = nil
	} else if asString(payload, "snapshot", "") == "" {
		if err := normalizeBaseDiskPayload(uid, payload); err != nil {
			return "", err
		}
	}
	if diskSize != 0 {
		blocks, err := vmconfig.ApplyDiskSize(asStringSlice(payload, "block"), sizeBaseDisk, diskSize)
		if err != nil {
			return "", fmt.Errorf("vm: %w", err)
		}
		payload["block"] = blocks
	}
	delete(payload, "disk_size")

	s.mu.Lock()
	if s.vms == nil {
		s.vms = make(map[string]*vmController)
	}
	s.mu.Unlock()

	if sshAccess == nil {
		if previous != nil {
			previous.mu.Lock()
			privateKeyPEM, publicKeyPEM, sshUser = previous.sshPrivateKey, previous.sshPublicKey, previous.sshUser
			previous.mu.Unlock()
		} else {
			privateKeyPEM, publicKeyPEM, err = generateVMSSHKeyPair()
			if err != nil {
				return "", err
			}
		}
	}

	consoleSession := control.NewConsoleSession()
	consoleSession.SetLogger(log)
	vmCtx, cancel := context.WithCancel(s.ctx)
	defer func() {
		if !started {
			cancel()
			consoleSession.SetOnClose(nil)
			_ = consoleSession.Close()
		}
	}()
	vmc := &vmController{
		ctx:                   vmCtx,
		cancel:                cancel,
		consoleSession:        consoleSession,
		uid:                   uid,
		runDone:               make(chan struct{}),
		startedAt:             time.Now(),
		memMiB:                asInt(payload, "mem", 1024),
		numCPU:                asInt(payload, "cpu", 1),
		iso:                   asString(payload, "iso", ""),
		serialConsole:         asBool(payload, "serial_console", false),
		tap:                   asString(payload, "tap", ""),
		nat:                   asBool(payload, "nat", false),
		vhost:                 asBool(payload, "vhost", false),
		block:                 asStringSlice(payload, "block"),
		sshPrivateKey:         privateKeyPEM,
		sshPublicKey:          publicKeyPEM,
		sshUser:               sshUser,
		activityTimeout:       activityOptions.Timeout,
		activityDiskTimeout:   activityOptions.DiskTimeout,
		activityWakeOnNetwork: activityOptions.WakeOnNetwork,
		initLogs:              guestlog.NewBuffer(guestlog.DefaultLimit),
		guestConfig:           guestConfig,
	}
	consoleSession.SetOnClose(func() {
		log.Info("Console session closed; stopping VM")
		if err := vmc.Shutdown(); err != nil && !errors.Is(err, vmm.ErrVMClosed) {
			log.Error("VM shutdown after console close failed", "error", err)
		}
	})
	payload["uid"] = uid
	if asInt(payload, "vsock", 0) != 0 {
		if err := removeStaleVSockSocket(log, vmconfig.VSockSocketPath(s.socketPath, uid)); err != nil {
			return "", err
		}
	}
	var blockDevices []*virtio.BlockDevice
	cfg, netCfg, closeDisks, err := buildStartConfig(vmconfig.Options{
		UID:                  uid,
		NetworkUID:           asString(payload, "network_uid", ""),
		SnapshotPath:         boot.SnapshotPath,
		NoEncryption:         snapshotOptions.NoEncryption,
		FirmwarePath:         boot.FirmwarePath,
		KernelPath:           boot.KernelPath,
		InitrdPath:           boot.InitrdPath,
		UKIPath:              boot.UKIPath,
		BlockSpecs:           asStringSlice(payload, "block"),
		ISOPath:              asString(payload, "iso", ""),
		IOUring:              ioUring,
		IOUringQueueDepth:    ioUringDepth,
		Cmdline:              asString(payload, "cmdline", ""),
		SerialConsole:        asBool(payload, "serial_console", false),
		MemMiB:               asInt(payload, "mem", 1024),
		MemoryBalancing:      memoryBalancing,
		MemoryMinMiB:         memoryMinimum,
		NestedVirtualization: nestedVirtualization,
		NumCPU:               asInt(payload, "cpu", 1),
		TapName:              asString(payload, "tap", ""),
		MAC:                  asString(payload, "mac", ""),
		Switch:               asBool(payload, "switch", false),
		NATMode:              asBool(payload, "nat", false),
		VhostNet:             asBool(payload, "vhost", false),
		NetworkInterfaces:    interfaces,
		VSOCKCID:             uint64(asInt(payload, "vsock-cid", 0)),
		VSOCKPort:            uint32(asInt(payload, "vsock", 0)),
		VSOCKSocket:          vmconfig.VSockSocketPath(s.socketPath, uid),
		InitLogService:       vmc.initLogs.Serve,
		GuestConfig:          guestConfig,
		ConsoleIn:            consoleSession,
		ConsoleOut:           consoleSession,
		OnBlockDevice: func(device *virtio.BlockDevice) {
			blockDevices = append(blockDevices, device)
		},
	}, true, vmconfig.Build)
	defer func() {
		if !started {
			closeDisks()
		}
	}()
	if err != nil {
		log.Error("VM configuration failed", "error", err)
		cancel()
		consoleSession.SetOnClose(nil)
		_ = consoleSession.Close()
		return "", err
	}
	vmc.closeDisks = closeDisks
	vmc.switchSocket = s.switchSocket
	// Snapshot hardware and disk copies replace CLI/form defaults.
	vmc.memMiB, vmc.numCPU = cfg.MemSize>>20, cfg.NumCPU
	vmc.firmware, vmc.kernel, vmc.initrd = cfg.SnapshotConfig.FirmwarePath, cfg.SnapshotConfig.KernelPath, cfg.SnapshotConfig.InitrdPath
	vmc.uki = cfg.SnapshotConfig.UKIPath
	vmc.iso, vmc.cmdline, vmc.serialConsole = cfg.SnapshotConfig.ISOPath, cfg.SnapshotConfig.Cmdline, cfg.SnapshotConfig.SerialConsole
	vmc.tap, vmc.nat, vmc.vhost = cfg.SnapshotConfig.TapName, cfg.SnapshotConfig.NATMode, cfg.SnapshotConfig.VhostNet
	configuredNICs := cfg.SnapshotConfig.NetworkInterfaces
	if configuredNICs == nil && (cfg.SnapshotConfig.TapName != "" || cfg.SnapshotConfig.NATMode) {
		configuredNICs = []virtio.NetworkConfig{{Tap: cfg.SnapshotConfig.TapName, NAT: cfg.SnapshotConfig.NATMode, Vhost: cfg.SnapshotConfig.VhostNet}}
	}
	for _, nic := range configuredNICs {
		if nic.Tap == "" && !nic.NAT {
			continue
		}
		info := control.VMNetworkInterface{NetworkConfig: nic}
		if i := len(vmc.networkInterfaces); i < len(netCfg.Interfaces) {
			attached := netCfg.Interfaces[i]
			info.Tap = attached.TapName
			info.NATSubnet, info.NATGateway, info.NATGuestIP = attached.NATSubnet, attached.NATGateway, attached.NATGuestIP
		}
		vmc.networkInterfaces = append(vmc.networkInterfaces, info)
	}
	vmc.vsockCID, vmc.vsockPort = cfg.SnapshotConfig.VSOCKCID, cfg.SnapshotConfig.VSOCKPort
	if vmc.vsockPort != 0 && vmc.vsockCID == 0 {
		vmc.vsockCID = 3
	}
	vmc.block = append([]string(nil), cfg.SnapshotConfig.BlockSpecs...)
	if len(blockDevices) >= len(vmc.block) {
		// Build reports BlockSpecs in order, followed by any ISO device.
		vmc.blockDevices = blockDevices[:len(vmc.block)]
	}
	if netCfg.TapName != "" {
		vmc.tap = netCfg.TapName
	}
	if netCfg.VhostNet {
		vmc.vhost = true
	}
	if netCfg.NAT {
		vmc.nat = true
	}
	if netCfg.NATGuestIP != "" {
		vmc.nat = true
		vmc.natSubnet, vmc.natGateway, vmc.natGuestIP = netCfg.NATSubnet, netCfg.NATGateway, netCfg.NATGuestIP
	}
	if len(netCfg.NICs) > 0 {
		vmc.nics = append(vmc.nics[:0], netCfg.NICs...)
	}
	for _, device := range cfg.Devices {
		if block, ok := device.(*virtio.BlockDevice); ok && block.Metrics != nil {
			vmc.storage = append(vmc.storage, block.Metrics)
		}
		if vsock, ok := device.(*virtio.VSockDevice); ok {
			// In-process services are the kube-vm-init log channel and,
			// optionally, the guest configuration.
			if guestConfig != nil {
				vmc.guestConfigPort = vmconfig.CmdlinePort(cfg.SnapshotConfig.Cmdline, guestconfig.CmdlineKey)
			}
			for port := range vsock.HostServices {
				if port != vmc.guestConfigPort {
					vmc.initLogs.SetPort(port)
				}
			}
		}
	}

	cfg.Logger = log
	vmc.startPayload, err = coldStartPayload(cfg, payload, guestConfig, egressPolicy)
	if err != nil {
		return "", err
	}
	m, err := newVMWithNetwork(cfg)
	if err != nil {
		log.Error("VMM creation failed", "error", err)
		return "", fmt.Errorf("vm: start failed: %w", err)
	}

	vmc.vm = m
	if egressPolicy != nil {
		if err := vmc.startEgress(*egressPolicy, s.recordEgress); err != nil {
			log.Error("Egress filter startup failed", "error", err)
			_ = vmc.Shutdown()
			return "", fmt.Errorf("vm: egress filter: %w", err)
		}
	}
	if err := vmc.registerSwitchPorts(func(name string) error {
		return exec.Command("ip", "link", "set", "dev", name, "up").Run()
	}); err != nil {
		log.Error("Switch port registration failed", "error", err)
		if cleanupErr := vmc.Shutdown(); cleanupErr != nil {
			// Keep failed removals reachable through the control socket for retry.
			close(vmc.runDone)
			s.mu.Lock()
			s.vms[uid] = vmc
			s.mu.Unlock()
			return "", errors.Join(err, fmt.Errorf("cleanup after switch registration: %w", cleanupErr))
		}
		return "", err
	}
	consolePath := s.socketPath + "." + uid + ".console"
	consoleErrC := make(chan error, 1)
	go func() {
		if err := control.ServeConsole(vmCtx, consolePath, consoleSession); err != nil {
			select {
			case consoleErrC <- err:
			default:
			}
			log.Error("Console server stopped", "socket", consolePath, "error", err)
		}
	}()
	if err := waitForConsoleSocket(vmCtx, consolePath, consoleErrC, 2*time.Second); err != nil {
		log.Error("Console startup failed", "socket", consolePath, "error", err)
		_ = vmc.Shutdown()
		return "", fmt.Errorf("vm: console startup failed: %w", err)
	}

	s.mu.Lock()
	if err := s.storeInstance(vmc); err != nil {
		s.mu.Unlock()
		_ = vmc.Shutdown()
		return "", fmt.Errorf("persist VM: %w", err)
	}
	s.vms[uid] = vmc
	s.mu.Unlock()

	go func() {
		defer close(vmc.runDone)
		defer func() {
			_ = consoleSession.Close()
			if err := os.Remove(consolePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Warn("Failed to remove console socket", "socket", consolePath, "error", err)
			}
		}()

		vmc.finishRun(m.Run(vmCtx))
		s.mu.Lock()
		if s.vms[uid] == vmc {
			if err := s.storeInstance(vmc); err != nil {
				log.Error("Failed to persist stopped VM", "error", err)
			}
		}
		s.mu.Unlock()
	}()

	started = true
	log.Info("VM started",
		"cpus", vmc.numCPU,
		"mem_mib", vmc.memMiB,
		"snapshot", asString(payload, "snapshot", ""),
		"tap", vmc.tap,
		"nat", vmc.nat,
		"guest_ip", vmc.natGuestIP,
		"console", consolePath,
	)
	go vmc.monitorActivity(vmCtx)
	return uid, nil
}

func (s *vmServer) Connect(uid string) error {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil || vm.vm == nil {
		return errors.New("vm: instance is not running")
	}
	return nil
}

func (s *vmServer) Pause(uid string) error {
	return s.PauseWithOptions(uid, control.PauseOptions{})
}

func (s *vmServer) ProtectMemory(uid string) error {
	s.mu.Lock()
	vm := s.vms[uid]
	s.mu.Unlock()
	if vm == nil {
		return errors.New("vm: instance is not running")
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.vm == nil || vm.shuttingDown {
		return errors.New("vm: instance is not running")
	}
	if err := vm.vm.ProtectMemory(); err != nil {
		return err
	}
	vm.logger().Info("VM memory protected")
	return nil
}

func (s *vmServer) PauseWithOptions(uid string, options control.PauseOptions) error {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil {
		return errors.New("vm: instance is not running")
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.vm == nil || vm.shuttingDown {
		return errors.New("vm: instance is not running")
	}
	vm.activity = activityTracker{}
	vm.autoPausedSince = time.Time{}
	if err := vm.vm.Pause(vmm.PauseOptions{ToDisk: options.ToDisk, WakeOnNetwork: options.WakeOnNetwork, NoEncryption: options.NoEncryption}); err != nil {
		vm.logger().Error("VM pause failed", "to_disk", options.ToDisk, "error", err)
		return err
	}
	vm.logger().Info("VM paused", "to_disk", options.ToDisk, "wake_on_network", options.WakeOnNetwork)
	return nil
}

func (s *vmServer) Resume(uid string) error {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil {
		return errors.New("vm: instance is not running")
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.vm == nil || vm.shuttingDown {
		return errors.New("vm: instance is not running")
	}
	vm.activity = activityTracker{}
	vm.autoPausedSince = time.Time{}
	wasPaused := vm.vm.IsPaused()
	if err := vm.vm.Resume(); err != nil {
		vm.logger().Error("VM resume failed", "error", err)
		return err
	}
	if wasPaused {
		vm.logger().Info("VM resumed")
	}
	return nil
}

func (s *vmServer) Save(uid, path string) error {
	return s.SaveWithOptions(uid, path, control.SnapshotOptions{})
}

func (s *vmServer) SaveWithOptions(uid, path string, options control.SnapshotOptions) error {
	var err error
	path, err = vmconfig.ResolveSnapshotPath(path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil || vm.vm == nil {
		return errors.New("vm: instance is not running")
	}
	started := time.Now()
	if err := vm.vm.SaveState(path, vmm.SnapshotOptions{NoEncryption: options.NoEncryption}); err != nil {
		vm.logger().Error("VM snapshot save failed", "path", path, "error", err)
		return err
	}
	vm.logger().Info("VM snapshot saved", "path", path, "encrypted", !options.NoEncryption, "duration", time.Since(started))
	return nil
}

func (s *vmServer) Restore(uid, path string) error {
	return s.RestoreWithOptions(uid, path, control.SnapshotOptions{})
}

func (s *vmServer) RestoreWithOptions(uid, path string, options control.SnapshotOptions) error {
	var err error
	path, err = vmconfig.ResolveSnapshotPath(path)
	if err != nil {
		return err
	}
	state, err := vmm.ReadSnapshotWithOptions(path, vmm.SnapshotOptions{NoEncryption: options.NoEncryption})
	if err != nil {
		return err
	}
	// Reject missing/corrupt/old checkpoints before stopping a running VM.
	if err := vmconfig.ValidateSnapshotAssets(path, state); err != nil {
		return err
	}
	if err := state.ValidateHost(); err != nil {
		return err
	}
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil || vm.vm == nil {
		return errors.New("vm: instance is not running")
	}
	if options.NoEncryption || !memorycrypt.Default.Configured() {
		vm.mu.Lock()
		protected := vm.vm != nil && vm.vm.IsMemoryProtected()
		vm.mu.Unlock()
		if protected {
			return errors.New("protected memory cannot be replaced from a plaintext snapshot")
		}
	}
	vm.logger().Info("Restoring VM from snapshot", "path", path)
	if err := s.Shutdown(uid); err != nil {
		return fmt.Errorf("stop VM before checkpoint restore: %w", err)
	}
	if vm.runDone != nil {
		select {
		case <-vm.runDone:
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-time.After(10 * time.Second):
			return errors.New("timed out waiting for old VM cleanup; checkpoint is unchanged")
		}
	}
	vm.mu.Lock()
	timeout := vm.activityTimeout
	diskTimeout, wake := vm.activityDiskTimeout, vm.activityWakeOnNetwork
	vm.mu.Unlock()
	_, err = s.Start(uid, map[string]any{"snapshot": path, "activity_timeout": timeout.String(),
		"activity_disk_timeout": diskTimeout.String(), "wake_on_network": wake, "no_encryption": options.NoEncryption})
	if err != nil {
		vm.logger().Error("VM snapshot restore failed", "path", path, "error", err)
		return err
	}
	vm.logger().Info("VM restored from snapshot", "path", path)
	return nil
}

func (s *vmServer) Shutdown(uid string) error {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	if !ok || vm == nil {
		delete(s.vms, uid)
		s.mu.Unlock()
		vmLogger(uid).Debug("VM stop requested for unknown VM")
		return nil
	}
	s.mu.Unlock()

	vm.logger().Info("VM stop requested")
	return vm.Shutdown()
}

func sortedPayloadKeys(payload map[string]any) []string {
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func generateUID() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 6)
	_, err := rand.Read(b)
	if err != nil {
		for i := range b {
			b[i] = alphabet[i%len(alphabet)]
		}
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func waitForConsoleSocket(ctx context.Context, socketPath string, errC <-chan error, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		if _, err := os.Stat(socketPath); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errC:
			if err != nil {
				return err
			}
		case <-deadline.C:
			return fmt.Errorf("timeout waiting for console socket %q", socketPath)
		case <-ticker.C:
		}
	}
}

// readURL reads body from a file path or URL.
// It supports file, http, and https schemes.
type vmController struct {
	startPayload          map[string]any
	activityTimeout       time.Duration
	activityDiskTimeout   time.Duration
	activityWakeOnNetwork bool
	autoPausedSince       time.Time
	activityDiskAttempted bool
	activity              activityTracker
	activityError         string
	closeDisks            func()
	switchSocket          string
	switchPorts           []string
	switchMu              sync.Mutex
	mu                    sync.Mutex
	ctx                   context.Context
	cancel                context.CancelFunc
	uid                   string
	startedAt             time.Time
	stoppedAt             time.Time
	memMiB                int
	numCPU                int
	firmware              string
	kernel                string
	uki                   string
	initrd                string
	iso                   string
	cmdline               string
	tap                   string
	nat                   bool
	vhost                 bool
	vsockCID              uint64
	vsockPort             uint32
	serialConsole         bool
	natSubnet             string
	natGateway            string
	natGuestIP            string
	sshPrivateKey         string
	sshPublicKey          string
	sshUser               string
	nics                  []vmnet.NICStatsSource
	networkInterfaces     []control.VMNetworkInterface
	storage               []*virtio.BlockMetrics
	block                 []string
	blockDevices          []*virtio.BlockDevice
	lastError             string
	hostCPUSec            float64
	hostCPUPercent        float64
	lastCPUAt             time.Time
	lastCPUSec            float64
	consoleSession        *control.ConsoleSession
	initLogs              *guestlog.Buffer
	guestConfig           *guestconfig.Config
	guestConfigPort       uint32
	vm                    *vmm.VM
	egress                *egress.Filter
	shuttingDown          bool
	shutdownDone          chan struct{}
	runDone               chan struct{}
}

type vmStats struct {
	MemoryBalloon       virtio.BalloonStatus         `json:"memory_balloon"`
	ActivityTimeout     string                       `json:"activity_timeout"`
	ActivityDiskTimeout string                       `json:"activity_disk_timeout"`
	WakeOnNetwork       bool                         `json:"wake_on_network"`
	UID                 string                       `json:"uid"`
	State               string                       `json:"state"`
	StartedAt           string                       `json:"started_at,omitempty"`
	UptimeSec           int64                        `json:"uptime_sec,omitempty"`
	MemMiB              int                          `json:"mem_mib,omitempty"`
	NumCPU              int                          `json:"num_cpu,omitempty"`
	Firmware            string                       `json:"firmware,omitempty"`
	Kernel              string                       `json:"kernel,omitempty"`
	UKI                 string                       `json:"uki,omitempty"`
	Initrd              string                       `json:"initrd,omitempty"`
	ISO                 string                       `json:"iso,omitempty"`
	Cmdline             string                       `json:"cmdline,omitempty"`
	Tap                 string                       `json:"tap,omitempty"`
	NAT                 bool                         `json:"nat,omitempty"`
	VhostNet            bool                         `json:"vhost_net,omitempty"`
	VSOCKCID            uint64                       `json:"vsock_cid,omitempty"`
	VSOCKPort           uint32                       `json:"vsock_port,omitempty"`
	NATSubnet           string                       `json:"nat_subnet,omitempty"`
	NATGateway          string                       `json:"nat_gateway,omitempty"`
	NATGuestIP          string                       `json:"nat_guest_ip,omitempty"`
	SSHPrivateKey       string                       `json:"ssh_private_key,omitempty"`
	SSHPublicKey        string                       `json:"ssh_public_key,omitempty"`
	SSHUser             string                       `json:"ssh_user,omitempty"`
	NICs                []nicStats                   `json:"nics,omitempty"`
	NetworkInterfaces   []control.VMNetworkInterface `json:"network_interfaces,omitempty"`
	Block               []string                     `json:"block,omitempty"`
	Storage             []virtio.BlockStats          `json:"storage,omitempty"`
	HostMemBytes        uint64                       `json:"host_mem_bytes,omitempty"`
	HostCPUSec          float64                      `json:"host_cpu_sec,omitempty"`
	HostCPUPct          float64                      `json:"host_cpu_pct,omitempty"`
	LastError           string                       `json:"last_error,omitempty"`
	GuestConfig         *guestconfig.Config          `json:"guest_config,omitempty"`
	GuestConfigPort     uint32                       `json:"guest_config_port,omitempty"`
}

type nicStats struct {
	Name      string `json:"name"`
	Mode      string `json:"mode"`
	RXPackets uint64 `json:"rx_packets"`
	RXBytes   uint64 `json:"rx_bytes"`
	TXPackets uint64 `json:"tx_packets"`
	TXBytes   uint64 `json:"tx_bytes"`
}

type frozenNICStats vmnet.NICStats

func (s frozenNICStats) Snapshot() vmnet.NICStats {
	return vmnet.NICStats(s)
}

type daemonStats struct {
	State          string  `json:"state"`
	StartedAt      string  `json:"started_at"`
	UptimeSec      int64   `json:"uptime_sec"`
	VMTotal        int     `json:"vm_total"`
	HostCPUPct     float64 `json:"host_cpu_pct"`
	RSSBytes       uint64  `json:"rss_bytes"`
	GoRoutines     int     `json:"go_routines"`
	HeapAllocBytes uint64  `json:"heap_alloc_bytes"`
	HeapObjects    uint64  `json:"heap_objects"`
}

func vmDetailsFromSnapshot(snap vmStats) control.VMDetails {
	out := control.VMDetails{
		MemoryBalloon:       snap.MemoryBalloon,
		ActivityTimeout:     snap.ActivityTimeout,
		ActivityDiskTimeout: snap.ActivityDiskTimeout,
		WakeOnNetwork:       snap.WakeOnNetwork,
		UID:                 snap.UID,
		State:               snap.State,
		StartedAt:           snap.StartedAt,
		UptimeSec:           snap.UptimeSec,
		MemMiB:              snap.MemMiB,
		NumCPU:              snap.NumCPU,
		Firmware:            snap.Firmware,
		Kernel:              snap.Kernel,
		UKI:                 snap.UKI,
		Initrd:              snap.Initrd,
		ISO:                 snap.ISO,
		Cmdline:             snap.Cmdline,
		Tap:                 snap.Tap,
		NAT:                 snap.NAT,
		VhostNet:            snap.VhostNet,
		VSOCKCID:            snap.VSOCKCID,
		VSOCKPort:           snap.VSOCKPort,
		NATSubnet:           snap.NATSubnet,
		NATGateway:          snap.NATGateway,
		NATGuestIP:          snap.NATGuestIP,
		SSHPrivateKey:       snap.SSHPrivateKey,
		SSHPublicKey:        snap.SSHPublicKey,
		SSHUser:             snap.SSHUser,
		HostMemBytes:        snap.HostMemBytes,
		HostCPUSec:          snap.HostCPUSec,
		HostCPUPct:          snap.HostCPUPct,
		LastError:           snap.LastError,
		GuestConfig:         snap.GuestConfig.Clone(),
		GuestConfigPort:     snap.GuestConfigPort,
		NetworkInterfaces:   append([]control.VMNetworkInterface(nil), snap.NetworkInterfaces...),
		Storage:             append([]virtio.BlockStats(nil), snap.Storage...),
	}
	if len(snap.Block) > 0 {
		out.Block = append([]string(nil), snap.Block...)
	}
	if len(snap.NICs) > 0 {
		out.NICs = make([]control.VMNIC, 0, len(snap.NICs))
		for _, nic := range snap.NICs {
			out.NICs = append(out.NICs, control.VMNIC{
				Name:      nic.Name,
				Mode:      nic.Mode,
				RXPackets: nic.RXPackets,
				RXBytes:   nic.RXBytes,
				TXPackets: nic.TXPackets,
				TXBytes:   nic.TXBytes,
			})
		}
	}
	return out
}

func (c *vmController) Status() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stateLocked()
}

func (c *vmController) stateLocked() string {
	if c.vm == nil {
		return "stopped"
	}
	if c.vm.IsPaused() {
		return "paused"
	}
	if !c.activity.idleSince.IsZero() {
		return "idle"
	}
	return "running"
}

func (c *vmController) Connect() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vm == nil {
		return errors.New("vm: instance is not running")
	}
	return nil
}

func (c *vmController) finishRun(err error) {
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, vmm.ErrVMClosed) {
		c.setLastError(err)
		c.logger().Error("VM exited with error", "error", err)
	} else {
		c.logger().Debug("VM run loop exited")
	}
	if err := c.Shutdown(); err != nil && !errors.Is(err, vmm.ErrVMClosed) {
		c.logger().Error("VM cleanup after exit failed", "error", err)
	}
}

func (c *vmController) logger() *slog.Logger {
	return vmLogger(c.uid)
}

func (c *vmController) Shutdown() error {
	return c.shutdown(safeCloseVM)
}

func (c *vmController) registerSwitchPorts(prepareTAP func(string) error) error {
	for i, nic := range c.networkInterfaces {
		if !nic.Switch {
			continue
		}
		if c.switchSocket == "" {
			return errors.New("vm: switch socket is not configured")
		}
		if err := prepareTAP(nic.Tap); err != nil {
			return fmt.Errorf("vm: bring switch TAP %s up: %w", nic.Tap, err)
		}
		port := switchclient.Port{
			ID: fmt.Sprintf("%s.eth%d", c.uid, i), Interface: nic.Tap, MAC: nic.MAC,
		}
		if _, err := switchclient.Register(c.ctx, c.switchSocket, port); err != nil {
			return fmt.Errorf("vm: register switch port %s: %w", port.ID, err)
		}
		c.switchPorts = append(c.switchPorts, port.ID)
		c.logger().Info("Switch port registered", "port", port.ID, "tap", port.Interface, "mac", port.MAC)
	}
	return nil
}

func (c *vmController) shutdown(closeVM func(*vmm.VM) error) error {
	c.mu.Lock()
	if c.vm == nil && !c.stoppedAt.IsZero() {
		c.mu.Unlock()
		return nil
	}
	if c.shuttingDown {
		c.mu.Unlock()
		return nil
	}
	c.shuttingDown = true
	c.shutdownDone = make(chan struct{})
	defer close(c.shutdownDone)
	vm := c.vm
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Unlock()
	c.logger().Debug("VM stopping")

	if c.consoleSession != nil {
		c.consoleSession.SetOnClose(nil)
		_ = c.consoleSession.Close()
	}

	var err error
	if vm != nil {
		err = closeVM(vm)
		if errors.Is(err, vmm.ErrVMClosed) {
			err = nil
		}
	}
	if err == nil && c.closeDisks != nil {
		c.closeDisks()
	}
	if err == nil {
		c.closeEgress()
	}
	c.switchMu.Lock()
	if len(c.switchPorts) > 0 {
		remaining := c.switchPorts[:0]
		for _, id := range c.switchPorts {
			if removeErr := switchclient.Remove(context.Background(), c.switchSocket, id); removeErr != nil {
				remaining = append(remaining, id)
				err = errors.Join(err, fmt.Errorf("remove switch port %s: %w", id, removeErr))
			} else {
				c.logger().Info("Switch port removed", "port", id)
			}
		}
		c.switchPorts = remaining
	}
	if len(c.switchPorts) > 0 {
		c.switchMu.Unlock()
		c.mu.Lock()
		c.shuttingDown = false
		c.lastError = err.Error()
		c.mu.Unlock()
		return err
	}
	c.switchMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shuttingDown = false
	if err == nil {
		c.vm = nil
		c.stoppedAt = time.Now()
		c.closeDisks = nil
		c.blockDevices = nil
		c.consoleSession = nil
		c.ctx = nil
		c.cancel = nil
		for i, nic := range c.nics {
			if nic != nil {
				c.nics[i] = frozenNICStats(nic.Snapshot())
			}
		}
		c.logger().Info("VM stopped", "uptime", c.stoppedAt.Sub(c.startedAt).Round(time.Second))
	} else {
		c.lastError = err.Error()
		c.logger().Error("VM stop failed", "error", err)
	}
	return err
}

func (c *vmController) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vm == nil
}

func (c *vmController) setLastError(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	c.lastError = err.Error()
	c.mu.Unlock()
}

func (c *vmController) snapshot(now time.Time) vmStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updateHostCPULocked(now)

	out := vmStats{
		ActivityTimeout:     c.activityTimeout.String(),
		ActivityDiskTimeout: c.activityDiskTimeout.String(),
		WakeOnNetwork:       c.activityWakeOnNetwork,
		UID:                 c.uid,
		State:               c.stateLocked(),
		MemMiB:              c.memMiB,
		NumCPU:              c.numCPU,
		Firmware:            c.firmware,
		Kernel:              c.kernel,
		UKI:                 c.uki,
		Initrd:              c.initrd,
		ISO:                 c.iso,
		Cmdline:             c.cmdline,
		Tap:                 c.tap,
		NAT:                 c.nat,
		VhostNet:            c.vhost,
		VSOCKCID:            c.vsockCID,
		VSOCKPort:           c.vsockPort,
		NATSubnet:           c.natSubnet,
		NATGateway:          c.natGateway,
		NATGuestIP:          c.natGuestIP,
		SSHPrivateKey:       c.sshPrivateKey,
		SSHPublicKey:        c.sshPublicKey,
		SSHUser:             c.sshUser,
		GuestConfig:         c.guestConfig.Clone(),
		GuestConfigPort:     c.guestConfigPort,
		HostMemBytes:        uint64(c.memMiB) << 20,
		HostCPUSec:          c.hostCPUSec,
		HostCPUPct:          c.hostCPUPercent,
		LastError:           c.lastError,
		NetworkInterfaces:   append([]control.VMNetworkInterface(nil), c.networkInterfaces...),
	}
	if c.vm == nil {
		out.HostMemBytes = 0
	} else {
		out.MemoryBalloon = c.vm.MemoryBalloon()
	}
	if len(c.block) > 0 {
		out.Block = append([]string(nil), c.block...)
	}
	for _, disk := range c.storage {
		if disk != nil {
			out.Storage = append(out.Storage, disk.Snapshot())
		}
	}
	if len(c.nics) > 0 {
		out.NICs = make([]nicStats, 0, len(c.nics))
		for _, nic := range c.nics {
			if nic == nil {
				continue
			}
			snap := nic.Snapshot()
			out.NICs = append(out.NICs, nicStats{
				Name:      snap.Name,
				Mode:      snap.Mode,
				RXPackets: snap.RXPackets,
				RXBytes:   snap.RXBytes,
				TXPackets: snap.TXPackets,
				TXBytes:   snap.TXBytes,
			})
		}
	}
	if !c.startedAt.IsZero() {
		out.StartedAt = c.startedAt.Format(time.RFC3339)
		end := now
		if !c.stoppedAt.IsZero() {
			end = c.stoppedAt
		}
		out.UptimeSec = int64(end.Sub(c.startedAt).Seconds())
	}
	return out
}

func (c *vmController) updateHostCPULocked(now time.Time) {
	if c.vm == nil {
		c.hostCPUPercent = 0
		return
	}

	total := 0.0
	for _, tid := range c.vm.ThreadIDs() {
		sec, err := hoststats.ReadTaskCPUSec(tid)
		if err != nil {
			continue
		}
		total += sec
	}

	c.hostCPUSec = total
	if !c.lastCPUAt.IsZero() {
		dt := now.Sub(c.lastCPUAt).Seconds()
		if dt > 0 {
			dcpu := total - c.lastCPUSec
			if dcpu < 0 {
				dcpu = 0
			}
			c.hostCPUPercent = (dcpu / dt) * 100
		}
	}
	c.lastCPUSec = total
	c.lastCPUAt = now
}

func (s *vmServer) vmStats() []vmStats {
	s.mu.Lock()
	vms := make([]*vmController, 0, len(s.vms))
	for _, vm := range s.vms {
		if vm != nil {
			vms = append(vms, vm)
		}
	}
	s.mu.Unlock()

	now := time.Now()
	stats := make([]vmStats, 0, len(vms))
	for _, vm := range vms {
		stats = append(stats, vm.snapshot(now))
	}
	sort.Slice(stats, func(i, j int) bool {
		return stats[i].UID < stats[j].UID
	})
	return stats
}

// Statistics exposes the web dashboard's data through the control socket.
func (s *vmServer) Statistics() control.StatsSnapshot {
	result := control.StatsSnapshot{Daemon: control.DaemonStats(s.daemonStats())}
	for _, vm := range s.vmStats() {
		details := vmDetailsFromSnapshot(vm)
		// Statistics must not disclose provisioning credentials.
		details.SSHPrivateKey, details.SSHPublicKey = "", ""
		result.VMs = append(result.VMs, details)
	}
	return result
}

func (s *vmServer) daemonStats() daemonStats {
	s.mu.Lock()
	count := len(s.vms)
	startedAt := s.startedAt
	s.mu.Unlock()

	snap := hoststats.CaptureDaemonSnapshot(s.Status(""), startedAt, count)
	return daemonStats{
		State:          snap.State,
		StartedAt:      snap.StartedAt,
		UptimeSec:      snap.UptimeSec,
		VMTotal:        snap.VMTotal,
		HostCPUPct:     snap.HostCPUPct,
		RSSBytes:       snap.RSSBytes,
		GoRoutines:     snap.GoRoutines,
		HeapAllocBytes: snap.HeapAllocBytes,
		HeapObjects:    snap.HeapObjects,
	}
}

func (s *vmServer) loadSavedConfigs() []map[string]any {
	if s.configsPath == "" {
		return nil
	}
	data, err := os.ReadFile(s.configsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		slog.Error("Saved VM configuration store read failed", "path", s.configsPath, "error", err)
		return nil
	}
	if len(data) == 0 {
		return nil
	}
	var items []map[string]any
	if err := json.Unmarshal(data, &items); err != nil {
		slog.Error("Saved VM configuration store is malformed", "path", s.configsPath, "error", err)
		return nil
	}
	for _, item := range items {
		if item == nil {
			continue
		}
		source := strings.ToLower(strings.TrimSpace(asString(item, "source", "saved")))
		if source != "template" && source != "recent" {
			source = "saved"
		}
		item["source"] = source
		if payload, ok := item["payload"].(map[string]any); ok {
			delete(payload, "provision")
		}
	}
	return items
}

func (s *vmServer) storeSavedConfigs(items []map[string]any) error {
	if s.configsPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.configsPath), 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config store: %w", err)
	}
	file, err := os.CreateTemp(filepath.Dir(s.configsPath), ".saved-configs-*")
	if err != nil {
		return fmt.Errorf("create config store: %w", err)
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write config store: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close config store: %w", err)
	}
	if err := os.Rename(file.Name(), s.configsPath); err != nil {
		return fmt.Errorf("replace config store: %w", err)
	}
	return nil
}

func (s *vmServer) listBaseDisks() ([]string, error) {
	return vmconfig.ListBaseDisks("")
}

// HTTP form launches already encode these fields; catalog/socket launches must
// apply the same conversion so GUI-created templates retain their CoW disks.
func normalizeCOWPayload(payload map[string]any) error {
	autoCOW, err := vmconfig.AutoCOWEnabled(payload)
	if err != nil {
		return err
	}
	fields := make(map[string]string, 2)
	for _, key := range []string{"cow_base", "cow_overlay"} {
		if value, present := payload[key]; present {
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s must be a string", key)
			}
			fields[key] = strings.TrimSpace(text)
		}
	}
	base, overlay := fields["cow_base"], fields["cow_overlay"]
	if autoCOW && base != "" && overlay == "" {
		payload["block"] = append(asStringSlice(payload, "block"), base)
	} else if base != "" || overlay != "" {
		spec, err := vmconfig.EncodeCOWBlockSpec(base, overlay)
		if err != nil {
			return err
		}
		payload["block"] = append(asStringSlice(payload, "block"), spec)
	}
	delete(payload, "cow_base")
	delete(payload, "cow_overlay")
	return nil
}

func normalizeBaseDiskPayload(uid string, payload map[string]any) error {
	if payload == nil {
		return nil
	}
	if uid == "" {
		return nil
	}
	if baseDisk := strings.TrimSpace(asString(payload, "base_disk", "")); baseDisk != "" {
		spec, err := vmconfig.EncodeBaseDiskCOWSpec(baseDisk, uid)
		if err != nil {
			return fmt.Errorf("prepare base disk %q: %w", baseDisk, err)
		}
		blocks := asStringSlice(payload, "block")
		blocks = append(blocks, spec)
		payload["block"] = blocks
		delete(payload, "base_disk")
	}
	blocks := asStringSlice(payload, "block")
	if len(blocks) == 0 {
		return nil
	}
	filtered := make([]string, 0, len(blocks))
	for _, block := range blocks {
		candidate := strings.TrimSpace(block)
		if candidate == "" {
			continue
		}
		// Catalog base disks are shared and immutable, so even a read-only
		// reference gets a per-VM overlay; other ":ro" blocks pass through.
		baseCandidate, _ := strings.CutSuffix(candidate, ":ro")
		if resolved, err := vmconfig.ResolveBaseDisk(baseCandidate); err == nil && resolved != "" {
			spec, err := vmconfig.EncodeBaseDiskCOWSpec(resolved, uid)
			if err != nil {
				return fmt.Errorf("prepare base disk %q: %w", candidate, err)
			}
			filtered = append(filtered, spec)
			continue
		}
		filtered = append(filtered, block)
	}
	payload["block"] = filtered
	return nil
}

func (s *vmServer) saveConfig(item map[string]any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.saveConfigLocked(item)
	if err == nil {
		slog.Info("VM configuration saved", "config", asString(saved, "id", ""), "source", asString(saved, "source", ""))
	}
	return saved, err
}

func (s *vmServer) saveConfigLocked(item map[string]any) (map[string]any, error) {
	if item == nil {
		return nil, fmt.Errorf("config payload is required")
	}
	name, _ := item["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("config name is required")
	}
	payload, ok := item["payload"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("config payload is required")
	}
	if _, present := payload["no_encryption"]; present {
		return nil, errors.New("no_encryption is operation-only and cannot be saved in configurations or templates")
	}
	if _, exists := payload["provision"]; exists {
		return nil, errors.New("provisioning entries cannot be saved")
	}
	if value, exists := payload["ssh_access"]; exists {
		if value == nil {
			return nil, errors.New("ssh_access must be an object")
		}
		if _, err := diskimage.ParseSSHAccess(value); err != nil {
			return nil, err
		}
	}
	if _, err := guestconfig.FromPayload(payload["guest_config"]); err != nil {
		return nil, err
	}
	if _, err := vmconfig.AutoCOWEnabled(payload); err != nil {
		return nil, err
	}
	if _, err := control.ParseActivityOptions(payload); err != nil {
		return nil, err
	}
	if _, _, err := control.ParseMemoryOptions(payload); err != nil {
		return nil, err
	}
	nestedVirtualization, err := control.ParseNestedVirtualization(payload)
	if err != nil {
		return nil, err
	}
	if nestedVirtualization && strings.TrimSpace(asString(payload, "snapshot", "")) != "" {
		return nil, errors.New("nested virtualization cannot be combined with snapshot restore")
	}
	diskSize, err := vmconfig.DiskSizeOption(payload)
	if err != nil {
		return nil, err
	}
	if diskSize != 0 && strings.TrimSpace(asString(payload, "snapshot", "")) != "" {
		return nil, errors.New("disk_size cannot be combined with snapshot restore")
	}
	id := strings.TrimSpace(asString(item, "id", ""))
	if id == "global-default" {
		return nil, errors.New("the global default configuration is read-only")
	}
	if id == "" {
		id = fmt.Sprintf("saved-%d", time.Now().UnixNano())
	}
	items := s.loadSavedConfigs()
	source := "saved"
	createdAt := asString(item, "created_at", time.Now().UTC().Format(time.RFC3339))
	for _, cfg := range items {
		if cfg["id"] == id {
			// Legacy browser imports may be replayed by another tab. Never
			// overwrite an entry that has already been saved or promoted.
			if item["import_only"] == true {
				return cfg, nil
			}
			source = asString(cfg, "source", "saved")
			createdAt = asString(cfg, "created_at", createdAt)
			break
		}
	}
	source = strings.ToLower(strings.TrimSpace(asString(item, "source", source)))
	if source != "saved" && source != "template" && source != "recent" {
		return nil, fmt.Errorf("invalid configuration source %q", source)
	}
	newItem := map[string]any{
		"id":         id,
		"name":       name,
		"payload":    payload,
		"created_at": createdAt,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
		"source":     source,
	}
	// Legacy browser recents retain their original ordering when first imported.
	if source == "recent" {
		newItem["updated_at"] = asString(item, "updated_at", asString(newItem, "updated_at", ""))
	}
	updated := false
	for i, cfg := range items {
		if cfg["id"] == id {
			items[i] = newItem
			updated = true
			break
		}
	}
	if !updated {
		items = append(items, newItem)
	}
	if err := s.storeSavedConfigs(items); err != nil {
		return nil, err
	}
	return newItem, nil
}

func (s *vmServer) deleteConfig(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("id is required")
	}
	if id == "global-default" {
		return errors.New("the global default configuration is read-only")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.loadSavedConfigs()
	filtered := make([]map[string]any, 0, len(items))
	for _, cfg := range items {
		if asString(cfg, "id", "") != id {
			filtered = append(filtered, cfg)
		}
	}
	if err := s.storeSavedConfigs(filtered); err != nil {
		return err
	}
	if len(filtered) != len(items) {
		slog.Info("VM configuration deleted", "config", id)
	}
	return nil
}

func (s *vmServer) defaultConfigs() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	configs := make([]map[string]any, 0, 4)
	if len(s.defaultStart) > 0 {
		payload := make(map[string]any, len(s.defaultStart))
		for k, v := range s.defaultStart {
			if k == "provision" || k == "ssh_access" {
				continue
			}
			if blocks, ok := v.([]string); ok {
				cp := make([]string, len(blocks))
				copy(cp, blocks)
				payload[k] = cp
				continue
			}
			payload[k] = v
		}
		configs = append(configs, map[string]any{
			"id":      "global-default",
			"name":    "Global Default",
			"source":  "global",
			"payload": payload,
		})
	}
	for _, cfg := range s.loadSavedConfigs() {
		if cfg != nil {
			configs = append(configs, cfg)
		}
	}
	sort.SliceStable(configs, func(i, j int) bool {
		return asString(configs[i], "updated_at", asString(configs[i], "created_at", "")) >
			asString(configs[j], "updated_at", asString(configs[j], "created_at", ""))
	})
	return configs
}

// Both transports use the same catalog and persistence rules; clients never
// infer a storage path from the socket (VMDir may be configured independently).
func (s *vmServer) Configs() []map[string]any { return s.defaultConfigs() }

func (s *vmServer) SaveConfig(item map[string]any) (map[string]any, error) {
	return s.saveConfig(item)
}

func (s *vmServer) DeleteConfig(id string) error { return s.deleteConfig(id) }

func (s *vmServer) PromoteConfig(id string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "global-default" {
		return nil, errors.New("the global default configuration is read-only")
	}
	for _, cfg := range s.loadSavedConfigs() {
		if cfg["id"] == id {
			cfg["source"] = "template"
			promoted, err := s.saveConfigLocked(cfg)
			if err == nil {
				slog.Info("VM configuration promoted to template", "config", id)
			}
			return promoted, err
		}
	}
	return nil, fmt.Errorf("configuration %q not found", id)
}

func (s *vmServer) defaultStartPayload() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]any, len(s.defaultStart))
	for k, v := range s.defaultStart {
		if k == "provision" || k == "ssh_access" {
			continue
		}
		if blocks, ok := v.([]string); ok {
			cp := make([]string, len(blocks))
			copy(cp, blocks)
			out[k] = cp
			continue
		}
		out[k] = v
	}
	return out
}

func (s *vmServer) consoleSocket(uid string) (string, error) {
	s.mu.Lock()
	vm, ok := s.vms[uid]
	s.mu.Unlock()
	if !ok || vm == nil || vm.vm == nil {
		return "", errors.New("vm: instance is not running")
	}
	return s.socketPath + "." + uid + ".console", nil
}

func safeCloseVM(vm *vmm.VM) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during vmm.Close: %v", r)
			slog.Error("Panic during VMM close", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	return vm.Close()
}

func asString(payload map[string]any, key, def string) string {
	if payload == nil {
		return def
	}
	if v, ok := payload[key]; ok {
		switch val := v.(type) {
		case string:
			if val != "" {
				return val
			}
		case fmt.Stringer:
			if s := val.String(); s != "" {
				return s
			}
		}
	}
	return def
}

func asInt(payload map[string]any, key string, def int) int {
	if payload == nil {
		return def
	}
	if v, ok := payload[key]; ok {
		switch val := v.(type) {
		case int:
			return val
		case int32:
			return int(val)
		case int64:
			return int(val)
		case float64:
			return int(val)
		case string:
			if n, err := strconv.Atoi(val); err == nil {
				return n
			}
		}
	}
	return def
}

func asBool(payload map[string]any, key string, def bool) bool {
	if payload == nil {
		return def
	}
	v, ok := payload[key]
	if !ok || v == nil {
		return def
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		norm := strings.ToLower(strings.TrimSpace(val))
		switch norm {
		case "1", "true", "t", "yes", "y", "on":
			return true
		case "0", "false", "f", "no", "n", "off", "":
			return false
		default:
			return def
		}
	case int:
		return val != 0
	case int32:
		return val != 0
	case int64:
		return val != 0
	case float64:
		return val != 0
	default:
		return def
	}
}

func asStringSlice(payload map[string]any, key string) []string {
	if payload == nil {
		return nil
	}
	v, ok := payload[key]
	if !ok || v == nil {
		return nil
	}

	appendSplit := func(out []string, raw string) []string {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' }) {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
		return out
	}

	if ss, ok := v.([]string); ok {
		out := make([]string, 0, len(ss))
		for _, s := range ss {
			out = appendSplit(out, s)
		}
		return out
	}

	if aa, ok := v.([]any); ok {
		out := make([]string, 0, len(aa))
		for _, item := range aa {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				continue
			}
			out = appendSplit(out, s)
		}
		return out
	}

	if s, ok := v.(string); ok {
		return appendSplit(nil, s)
	}

	return nil
}
