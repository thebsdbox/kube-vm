package vmconfig

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/pkg/guestconfig"
	"kube-vm/virtio"
	"kube-vm/vmm"
)

func TestBuildVSockSocketAndCmdline(t *testing.T) {
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmdline := range []string{"", "console=hvc0 ginit.vsock_port=9000"} {
		socket := filepath.Join(t.TempDir(), "host.sock")
		cfg, _, err := Build(Options{KernelPath: kernel, VSOCKPort: 9000, VSOCKSocket: socket, Cmdline: cmdline})
		if err != nil {
			t.Fatal(err)
		}
		device, ok := cfg.Devices[0].(*virtio.VSockDevice)
		if !ok || device.GuestCID != 3 || device.Backend.Path != socket || device.Backend.Port != 9000 {
			t.Fatalf("device: %#v", cfg.Devices)
		}

		if got := strings.Count(cfg.SnapshotConfig.Cmdline, "ginit.vsock_port="); got != 1 {
			t.Fatalf("cmdline has %d ports: %s", got, cfg.SnapshotConfig.Cmdline)
		}
		if cmdline == "" && !strings.Contains(cfg.SnapshotConfig.Cmdline, "ginit.vsock_port=9000") {
			t.Fatalf("missing port: %s", cfg.SnapshotConfig.Cmdline)
		}
		if err := device.Backend.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(socket); !os.IsNotExist(err) {
			t.Fatalf("socket not removed: %v", err)
		}
	}
}

func TestBuildNestedVirtualizationOptInAndSnapshotExclusion(t *testing.T) {
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Build(Options{KernelPath: kernel, NestedVirtualization: true})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.NestedVirtualization {
		t.Fatal("nested virtualization was not propagated to VMM config")
	}

	for _, opts := range []Options{
		{NestedVirtualization: true, SnapshotPath: "checkpoint"},
		{NestedVirtualization: true, Snapshot: &vmm.VMSnapshot{}},
	} {
		if _, _, err := Build(opts); err == nil || !strings.Contains(err.Error(), "cannot be combined with snapshot restore") {
			t.Fatalf("Build(%+v) error = %v, want nested snapshot rejection", opts, err)
		}
	}
}

func TestBuildRejectsGuestOnlyOrMismatchedVSockPort(t *testing.T) {
	for _, tt := range []struct {
		cmdline string
		port    uint32
		want    string
	}{
		{"console=hvc0 ginit.vsock_port=1024", 9000, "does not match"},
		{"console=hvc0 ginit.vsock_port=0", 0, "invalid ginit.vsock_port"},
		{"console=hvc0 ginit.vsock_port=nope", 0, "invalid ginit.vsock_port"},
		{"console=hvc0 ginit.vsock_port=4294967296", 0, "invalid ginit.vsock_port"},
	} {
		_, _, err := build(Options{Cmdline: tt.cmdline, VSOCKPort: tt.port}, nil)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("cmdline=%q, port=%d: error=%v, want %q", tt.cmdline, tt.port, err, tt.want)
		}
	}
}

func TestBuildInfersVSockFromGuestCmdline(t *testing.T) {
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "bridge.sock")
	cfg, _, err := Build(Options{
		KernelPath:  kernel,
		Cmdline:     "console=hvc0 ginit.vsock_port=1024",
		VSOCKSocket: socket,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SnapshotConfig.VSOCKPort != 1024 {
		t.Fatalf("snapshot vsock port = %d, want 1024", cfg.SnapshotConfig.VSOCKPort)
	}
	device, ok := cfg.Devices[0].(*virtio.VSockDevice)
	if !ok || device.Backend.Port != 1024 || device.Backend.Path != socket {
		t.Fatalf("missing inferred host bridge: %#v", cfg.Devices)
	}
	if err := device.Backend.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildVSockFailureCleansListener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.sock")
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := &vmm.VMSnapshot{}
	_, _, err := build(Options{VSOCKPort: 9000, VSOCKSocket: path}, state)
	if err == nil {
		t.Fatal("expected snapshot device mismatch")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("snapshot build left listener behind: %v", err)
	}
	if err := os.WriteFile(path, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = build(Options{KernelPath: kernel, VSOCKPort: 9000, VSOCKSocket: path}, nil)
	if err == nil {
		t.Fatal("accepted occupied socket path")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "unrelated" {
		t.Fatalf("clobbered existing path: %q, %v", data, err)
	}
}

func TestBlockDeviceFromSpecWithOverlayUsesCopyOnWriteStorage(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	basePath := filepath.Join(dir, "disk.img")
	overlayPath := filepath.Join(dir, "disk.overlay")
	baseData := bytes.Repeat([]byte("A"), 4096)
	if err := os.WriteFile(basePath, baseData, 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}

	spec, err := EncodeCOWBlockSpec(basePath, overlayPath)
	if err != nil {
		t.Fatalf("EncodeCOWBlockSpec: %v", err)
	}
	dev, err := blockDeviceFromSpec(spec, false)
	if err != nil {
		t.Fatalf("blockDeviceFromSpec: %v", err)
	}
	if dev.ReadOnly {
		t.Fatal("device unexpectedly marked read-only")
	}
	if dev.Metrics == nil {
		t.Fatal("missing storage statistics")
	}
	metrics := dev.Metrics.Snapshot()
	if metrics.Spec != spec || metrics.CapacityBytes != uint64(len(baseData)) || metrics.ReadOnly {
		t.Fatalf("storage metadata: %+v", metrics)
	}

	writer, ok := dev.Storage.(io.WriterAt)
	if !ok {
		t.Fatal("storage does not implement io.WriterAt")
	}

	patch := []byte("BBBB")
	if n, err := writer.WriteAt(patch, 128); err != nil || n != len(patch) {
		t.Fatalf("WriteAt = (%d, %v), want (%d, nil)", n, err, len(patch))
	}

	readBack := make([]byte, len(patch))
	if _, err := dev.Storage.ReadAt(readBack, 128); err != nil {
		t.Fatalf("ReadAt overlay-backed storage: %v", err)
	}
	if !bytes.Equal(readBack, patch) {
		t.Fatalf("overlay-backed read = %q, want %q", readBack, patch)
	}

	baseCheck, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("ReadFile base: %v", err)
	}
	if bytes.Equal(baseCheck[128:128+len(patch)], patch) {
		t.Fatalf("base image mutated: got %q", baseCheck[128:128+len(patch)])
	}
}

func TestBlockDeviceFromSpecLegacyOverlayQueryStillWorks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	basePath := filepath.Join(dir, "disk.img")
	overlayPath := filepath.Join(dir, "disk.overlay")
	if err := os.WriteFile(basePath, bytes.Repeat([]byte("X"), 4096), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}

	dev, err := blockDeviceFromSpec(basePath+"?overlay="+overlayPath, false)
	if err != nil {
		t.Fatalf("legacy overlay query blockDeviceFromSpec: %v", err)
	}
	if _, ok := dev.Storage.(io.WriterAt); !ok {
		t.Fatal("legacy overlay query storage does not implement io.WriterAt")
	}
}

func TestBlockDeviceFromSpecCreatesMissingOverlayParentDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	baseDir := filepath.Join(dir, "base")
	overlayDir := filepath.Join(dir, "missing", "nested")
	basePath := filepath.Join(baseDir, "disk.img")
	overlayPath := filepath.Join(overlayDir, "disk.overlay")
	if err := os.MkdirAll(filepath.Dir(basePath), 0o755); err != nil {
		t.Fatalf("MkdirAll base dir: %v", err)
	}
	if err := os.WriteFile(basePath, bytes.Repeat([]byte("X"), 4096), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}

	dev, err := blockDeviceFromSpec(basePath+"?overlay="+overlayPath, false)
	if err != nil {
		t.Fatalf("blockDeviceFromSpec with missing overlay dir: %v", err)
	}
	if _, ok := dev.Storage.(io.WriterAt); !ok {
		t.Fatal("storage does not implement io.WriterAt")
	}
	if _, err := os.Stat(overlayPath); err != nil {
		t.Fatalf("overlay file should be created automatically: %v", err)
	}
}

func TestMergeBlockSpecsAppendsCanonicalCOWSpecs(t *testing.T) {
	t.Parallel()

	merged, err := MergeBlockSpecs([]string{"/data/root.img:ro"}, []string{"/base/disk.img=/overlay/vm.overlay"})
	if err != nil {
		t.Fatalf("MergeBlockSpecs: %v", err)
	}
	if len(merged) != 2 {
		t.Fatalf("len(merged) = %d, want 2", len(merged))
	}
	if merged[0] != "/data/root.img:ro" {
		t.Fatalf("merged[0] = %q, want %q", merged[0], "/data/root.img:ro")
	}
	if want := "cow:/base/disk.img?overlay=%2Foverlay%2Fvm.overlay"; merged[1] != want {
		t.Fatalf("merged[1] = %q, want %q", merged[1], want)
	}
}

func TestNormalizeConsoleCmdlineUsesTTYS0WhenSerialConsoleEnabled(t *testing.T) {
	t.Parallel()

	if got := normalizeConsoleCmdline("", true); got != DefaultSerialConsoleCmdline {
		t.Fatalf("normalizeConsoleCmdline(empty, true) = %q, want %q", got, DefaultSerialConsoleCmdline)
	}
	if got := normalizeConsoleCmdline(DefaultVirtioConsoleCmdline, true); got != DefaultSerialConsoleCmdline {
		t.Fatalf("normalizeConsoleCmdline(default virtio, true) = %q, want %q", got, DefaultSerialConsoleCmdline)
	}
	custom := "console=ttyS1 root=/dev/vda"
	if got := normalizeConsoleCmdline(custom, true); got != custom {
		t.Fatalf("normalizeConsoleCmdline(custom, true) = %q, want %q", got, custom)
	}
}

func TestBuildAttachesInitLogService(t *testing.T) {
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := virtio.VSockService(func(conn net.Conn) { _ = conn.Close() })
	for _, tt := range []struct {
		cmdline string
		port    uint32
	}{
		{"console=hvc0", DefaultInitLogPort},
		{"console=hvc0 ginit.log_port=7000", 7000},
	} {
		cfg, _, err := Build(Options{KernelPath: kernel, VSOCKPort: 9000, VSOCKSocket: filepath.Join(t.TempDir(), "host.sock"), Cmdline: tt.cmdline, InitLogService: service})
		if err != nil {
			t.Fatal(err)
		}
		device := cfg.Devices[0].(*virtio.VSockDevice)
		if len(device.HostServices) != 1 || device.HostServices[tt.port] == nil {
			t.Fatalf("services: %v", device.HostServices)
		}
		if got := strings.Count(cfg.SnapshotConfig.Cmdline, "ginit.log_port="); got != 1 || !strings.Contains(cfg.SnapshotConfig.Cmdline, fmt.Sprintf("ginit.log_port=%d", tt.port)) {
			t.Fatalf("cmdline: %s", cfg.SnapshotConfig.Cmdline)
		}
		_ = device.Backend.Close()
	}

	// Without the kube-vm-init vsock proxy there is no log channel.
	cfg, _, err := Build(Options{KernelPath: kernel, InitLogService: service})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Devices) != 0 || strings.Contains(cfg.SnapshotConfig.Cmdline, "ginit.log_port") {
		t.Fatalf("log channel without vsock: %#v %s", cfg.Devices, cfg.SnapshotConfig.Cmdline)
	}
	// Without a service the cmdline is unchanged.
	cfg, _, err = Build(Options{KernelPath: kernel, VSOCKPort: 9000, VSOCKSocket: filepath.Join(t.TempDir(), "host.sock")})
	if err != nil {
		t.Fatal(err)
	}
	device := cfg.Devices[0].(*virtio.VSockDevice)
	if len(device.HostServices) != 0 || strings.Contains(cfg.SnapshotConfig.Cmdline, "ginit.log_port") {
		t.Fatalf("unexpected log channel: %v %s", device.HostServices, cfg.SnapshotConfig.Cmdline)
	}
	_ = device.Backend.Close()
}

func TestBuildServesGuestConfig(t *testing.T) {
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := virtio.VSockService(func(conn net.Conn) { _ = conn.Close() })
	guest := &guestconfig.Config{Hostname: "web", Network: &guestconfig.Network{Interfaces: []guestconfig.Interface{{Name: "eth0", Mode: "static", Addresses: []string{"10.0.0.5/24"}}}}}

	// No proxy port is needed: the config service attaches its own vsock
	// device, alongside the init log channel.
	cfg, _, err := Build(Options{KernelPath: kernel, Cmdline: "console=hvc0", GuestConfig: guest, InitLogService: logs})
	if err != nil {
		t.Fatal(err)
	}
	device := cfg.Devices[0].(*virtio.VSockDevice)
	if device.Backend != nil || device.GuestCID != 3 || len(device.HostServices) != 2 || device.HostServices[DefaultInitLogPort] == nil {
		t.Fatalf("device: %+v", device)
	}
	if CmdlinePort(cfg.SnapshotConfig.Cmdline, guestconfig.CmdlineKey) != guestconfig.DefaultPort {
		t.Fatalf("cmdline: %s", cfg.SnapshotConfig.Cmdline)
	}
	host, guestConn := net.Pipe()
	go device.HostServices[guestconfig.DefaultPort](host)
	doc, err := io.ReadAll(guestConn)
	if err != nil {
		t.Fatal(err)
	}
	served, err := guestconfig.Decode(bytes.NewReader(doc))
	if err != nil || served.Hostname != "web" || served.Network.Interfaces[0].Addresses[0] != "10.0.0.5/24" {
		t.Fatalf("served %q: %v", doc, err)
	}

	// An explicit port is honoured and not duplicated.
	cfg, _, err = Build(Options{KernelPath: kernel, Cmdline: "console=hvc0 ginit.config_port=4000", GuestConfig: guest})
	if err != nil {
		t.Fatal(err)
	}
	device = cfg.Devices[0].(*virtio.VSockDevice)
	if strings.Count(cfg.SnapshotConfig.Cmdline, "ginit.config_port=") != 1 || len(device.HostServices) != 1 || device.HostServices[4000] == nil {
		t.Fatalf("explicit port: %v %s", device.HostServices, cfg.SnapshotConfig.Cmdline)
	}

	for _, tt := range []struct {
		opts Options
		want string
	}{
		{Options{KernelPath: kernel, Cmdline: "ginit.config_port=0", GuestConfig: guest}, "invalid ginit.config_port"},
		{Options{KernelPath: kernel, Cmdline: "ginit.config_port=1025", GuestConfig: guest, InitLogService: logs}, "must differ"},
		{Options{KernelPath: kernel, GuestConfig: guest, VSOCKForwards: []string{fmt.Sprintf("%d=/run/other.sock", guestconfig.DefaultPort)}}, "guest configuration"},
		{Options{KernelPath: kernel, GuestConfig: &guestconfig.Config{Hostname: "bad_name"}}, "invalid hostname"},
	} {
		if _, _, err := Build(tt.opts); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("Build(%q) error = %v, want %q", tt.opts.Cmdline, err, tt.want)
		}
	}
}

func TestGuestConfigCarriesNATDHCP(t *testing.T) {
	if got := stripNATCmdline("console=hvc0 ip=dhcp root=/dev/vda dhcp=true ip=10.0.0.2"); got != "console=hvc0 root=/dev/vda ip=10.0.0.2" {
		t.Fatalf("stripNATCmdline = %q", got)
	}
	nics := []virtio.NetworkConfig{
		{NAT: true},
		{Switch: true},
		{NAT: true, MAC: "02:00:00:00:00:02"},
		{NAT: true},
	}
	user := &guestconfig.Config{Hostname: "web", Network: &guestconfig.Network{Interfaces: []guestconfig.Interface{
		{Name: "eth3", Mode: guestconfig.ModeStatic, Addresses: []string{"10.0.0.5/24"}},
	}}}
	served, err := withNATDHCP(user, nics)
	if err != nil {
		t.Fatal(err)
	}
	want := []guestconfig.Interface{
		{Name: "eth3", Mode: guestconfig.ModeStatic, Addresses: []string{"10.0.0.5/24"}},
		{Name: "eth0", Mode: guestconfig.ModeDHCP},
		{MAC: "02:00:00:00:00:02", Mode: guestconfig.ModeDHCP},
	}
	if !reflect.DeepEqual(served.Network.Interfaces, want) {
		t.Fatalf("served interfaces = %+v", served.Network.Interfaces)
	}
	if len(user.Network.Interfaces) != 1 {
		t.Fatalf("caller config mutated: %+v", user.Network.Interfaces)
	}
	served, err = withNATDHCP(&guestconfig.Config{Hostname: "web"}, nics[:1])
	if err != nil || served.Network == nil || len(served.Network.Interfaces) != 1 || served.Network.Interfaces[0].Name != "eth0" {
		t.Fatalf("no network: %+v %v", served.Network, err)
	}
}

func TestBuildRejectsInvalidInitLogPort(t *testing.T) {
	service := virtio.VSockService(func(conn net.Conn) { _ = conn.Close() })
	for _, cmdline := range []string{"ginit.log_port=0", "ginit.log_port=nope", "ginit.log_port=4294967296"} {
		_, _, err := build(Options{Cmdline: cmdline, VSOCKPort: 9000, InitLogService: service}, nil)
		if err == nil || !strings.Contains(err.Error(), "invalid ginit.log_port") {
			t.Fatalf("cmdline=%q: error=%v", cmdline, err)
		}
	}
	kernel := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "host.sock")
	_, _, err := Build(Options{KernelPath: kernel, VSOCKPort: 9000, VSOCKSocket: socket, InitLogService: service,
		VSOCKForwards: []string{fmt.Sprintf("%d=/run/other.sock", DefaultInitLogPort)}})
	if err == nil || !strings.Contains(err.Error(), "guest init logs") {
		t.Fatalf("port collision: %v", err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("bridge socket leaked after collision: %v", err)
	}
}
