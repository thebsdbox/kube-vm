//go:build linux

// Package vmm provides helpers for configuring and running a KVM virtual machine.
package vmm

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"kube-vm/kvm"
	"kube-vm/pkg/memorycrypt"
	"kube-vm/virtio"
	"kube-vm/virtio/mmio"
	"kube-vm/vmm/arch"

	"golang.org/x/sys/unix"
)

// Config describes a new VM.
type Config struct {

	// MemSize is the size of the VM's memory in bytes.
	// It must be a multiple of the host's page size.
	// If MemSize is 0, the VM will have 1G of memory.
	MemSize              int
	MemoryBalancing      bool
	MemoryMin            int
	// NestedVirtualization exposes the host's supported VMX or SVM features.
	NestedVirtualization bool

	// NumCPU is the number of VCPUs attached to the VM.
	// If NumCPU is 0, the VM will have one VCPU.
	NumCPU int

	// Devices configures the VM's virtio-mmio devices.
	Devices []virtio.DeviceConfig

	// Loader configures the VM's memory and registers.
	Loader Loader

	// SnapshotConfig records launch metadata that should be embedded in snapshots.
	SnapshotConfig SnapshotConfig

	// Snapshot boots from saved hardware/memory/device state instead of Loader.
	Snapshot *VMSnapshot

	// SerialIn and SerialOut configure an optional COM1/ttyS0 serial console.
	// When nil, no userspace serial device is attached.
	SerialIn  io.Reader
	SerialOut io.Writer

	// Arch, if set, is called to do arch-specific setup during VM creation.
	// If Arch is nil, a default implementation is used. Setting Arch is
	// probably only useful for testing, debugging, and development.
	Arch Arch
}

// VMInfo describes a configured VM in a form useful to the Loader.
// It is passed to the Loader's LoadMemory and LoadVCPU methods.
type VMInfo struct {

	// MemSize is the size of the VM's memory in bytes.
	// It is a multiple of the host's page size.
	MemSize int

	// NumCPU is the number of VCPUs attached to the VM.
	NumCPU int

	// Devices enumerates the VM's virtio-mmio devices.
	Devices []mmio.DeviceInfo
}

type Loader interface {

	// LoadMemory prepares the VM's memory before it boots.
	LoadMemory(info VMInfo, mem []byte) error

	// LoadVCPU prepares a VCPU before the VM boots.
	LoadVCPU(info VMInfo, slot int, regs *kvm.Regs, sregs *kvm.Sregs) error
}

type Arch interface {

	// SetupVM is called after the VM is created.
	// It sets up arch-specific "hardware" like the PIC.
	SetupVM(vm *kvm.VM) error

	// SetupMemory is called after the VM's memory is allocated.
	// It partitions the memory into regions. It can also write
	// arch-specific data to the memory if necessary.
	SetupMemory(mem []byte) ([]kvm.UserspaceMemoryRegion, error)

	// SetupVCPU is called after the VCPU is created and mmaped.
	// It sets up arch-specific features like MSRs and cpuid.
	SetupVCPU(slot int, vcpu *kvm.VCPU, state *kvm.VCPUState) error
}

type VM struct {
	fd            *kvm.VM
	mem           []byte
	cpu           []*vcpu
	mmio          *mmio.Bus
	balloon       *virtio.BalloonDevice
	serial        *serialDevice
	rtc           *rtcDevice
	irqf          map[int]int // irq:fd
	pciConfigMu   sync.Mutex
	pciConfigAddr uint32

	snapshotConfig       SnapshotConfig
	nestedVirtualization bool
	legacyVirtioIRQs     bool
	snapshotMu           sync.Mutex
	memoryOnly           bool     // snapshotMu protects the irreversible secret-injection guard
	ramLocked            bool     // snapshotMu protects the guest mapping's mlock state
	ramEncrypted         bool     // require authenticated format when reading this spill
	ramFile              *os.File // snapshotMu protects spilled RAM and its held I/O gate
	ramRelease           func()
	wakeEnabled          bool
	wakeArmed            atomic.Bool
	wakeRequested        atomic.Bool
	networkPending       atomic.Int64
	wakeC                chan struct{}
	wakeDone             chan struct{}

	mu        sync.Mutex
	doneC     chan struct{}
	pauseMu   sync.Mutex
	pauseCond *sync.Cond
	paused    bool
	pausedCPU int
	running   bool
	runExited bool
}

const (
	MemSizeMin     = 1 << 20 // 1M
	MemSizeDefault = 1 << 30 // 1G
	MemSizeMax     = 1 << 40 // 1T
	NumCPUMin      = 1
	NumCPUDefault  = 1
)

var (
	ErrOpenKVM             = errors.New("vmm: KVM is not available")
	ErrCompat              = errors.New("vmm: incompatible KVM")
	ErrConfig              = errors.New("vmm: invalid config")
	ErrGetVCPUMmapSize     = errors.New("vmm: get VCPU mmap size failed")
	ErrCreate              = errors.New("vmm: create failed")
	ErrSetup               = errors.New("vmm: setup failed")
	ErrAllocMemory         = errors.New("vmm: memory allocation failed")
	ErrSetupMemory         = errors.New("vmm: memory setup failed")
	ErrLoadMemory          = errors.New("vmm: memory load failed")
	ErrSetUserMemoryRegion = errors.New("vmm: set user memory region failed")
	ErrCreateVCPU          = errors.New("vmm: VCPU create failed")
	ErrMmapVCPU            = errors.New("vmm: VCPU mmap failed")
	ErrSetupVCPU           = errors.New("vmm: VCPU setup failed")
	ErrLoadVCPU            = errors.New("vmm: VCPU load failed")
	ErrVMClosed            = errors.New("vmm: VM closed")
	tgkill                 = unix.Tgkill
)

const snapshotMagic = "kube-vm-snapshot-v1"

// SnapshotConfig captures the launch metadata stored alongside VM state.
type SnapshotConfig struct {
	UID               string
	NetworkUID        string
	MemSize           int
	MemoryBalancing   bool
	MemoryMin         int
	NumCPU            int
	FirmwarePath      string
	KernelPath        string
	InitrdPath        string
	ISOPath           string
	Cmdline           string
	TapName           string
	NATMode           bool
	VhostNet          bool
	NetworkInterfaces []virtio.NetworkConfig
	SerialConsole     bool
	VSOCKCID          uint64
	VSOCKPort         uint32
	BlockSpecs        []string
}

func (cfg SnapshotConfig) withVMDefaults(memSize, numCPU int) SnapshotConfig {
	if cfg.MemSize == 0 {
		cfg.MemSize = memSize
	}
	if cfg.NumCPU == 0 {
		cfg.NumCPU = numCPU
	}
	if len(cfg.BlockSpecs) > 0 {
		cfg.BlockSpecs = append([]string(nil), cfg.BlockSpecs...)
	}
	if len(cfg.NetworkInterfaces) > 0 {
		cfg.NetworkInterfaces = append([]virtio.NetworkConfig(nil), cfg.NetworkInterfaces...)
	}
	return cfg
}

// vcpu collects a VCPU fd and its mmaped state.
type vcpu struct {
	fd       *kvm.VCPU
	mm       []byte
	stateMu  sync.Mutex
	opC      chan vcpuOp
	shutdown chan struct{}
	doneC    chan struct{}
	tid      int32
}

// vcpuOp is an operation to be performed on a vcpu thread.
type vcpuOp struct {
	F func() error
	C chan error
}

func vmLogf(m *VM, phase, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	fmt.Fprintf(os.Stderr, "kube-vm: vmm vm=%p: %s: %s\n", m, phase, msg)
}

func init() {
	// SIGURG is used to interrupt KVM_RUN on specific VCPU threads during teardown.
	// It must be actively handled (not ignored) for tgkill(SIGURG) to unblock ioctls.
	sigC := make(chan os.Signal, 16)
	signal.Notify(sigC, unix.SIGURG)
	go func() {
		for range sigC {
		}
	}()
}

// New creates a new VM.
func New(cfg Config) (*VM, error) {
	sys, err := os.Open("/dev/kvm")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOpenKVM, err)
	}

	defer sys.Close()

	if err := arch.ValidateKVM(sys); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompat, err)
	}

	cfg = cfg.withDefaults()
	cfg.SnapshotConfig = cfg.SnapshotConfig.withVMDefaults(cfg.MemSize, cfg.NumCPU)
	cfg.SnapshotConfig.MemoryBalancing = cfg.MemoryBalancing
	cfg.SnapshotConfig.MemoryMin = cfg.MemoryMin
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}

	// default arch
	if cfg.Arch == nil {
		a, err := arch.New(sys, cfg.NestedVirtualization)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSetup, err)
		}

		cfg.Arch = a
	}

	if ncfg, ok := cfg.Arch.(interface{ SetNumCPU(int) }); ok {
		ncfg.SetNumCPU(cfg.NumCPU)
	}

	vm, err := kvm.CreateVM(sys)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCreate, err)
	}

	// install arch-specific "hardware"
	if err := cfg.Arch.SetupVM(vm); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSetup, err)
	}

	// create memory
	mem, err := unix.Mmap(-1, 0, cfg.MemSize,
		unix.PROT_READ|unix.PROT_WRITE,
		unix.MAP_PRIVATE|unix.MAP_ANONYMOUS|unix.MAP_NORESERVE)

	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAllocMemory, err)
	}

	// partition memory
	mrs, err := cfg.Arch.SetupMemory(mem)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSetupMemory, err)
	}

	// install memory
	for _, mr := range mrs {
		if err := kvm.SetUserMemoryRegion(vm, &mr); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSetUserMemoryRegion, err)
		}
	}

	mmsz, err := kvm.GetVCPUMmapSize(sys)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrGetVCPUMmapSize, err)
	}

	// create VCPUs
	cpu := make([]*vcpu, cfg.NumCPU)
	for slot := range cpu {
		c := &vcpu{
			opC:      make(chan vcpuOp),
			shutdown: make(chan struct{}),
			doneC:    make(chan struct{}),
		}

		go func() {
			defer close(c.doneC)
			runtime.LockOSThread()
			atomic.StoreInt32(&c.tid, int32(unix.Gettid()))
			for {
				select {
				case <-c.shutdown:
					if c.fd != nil {
						_ = c.fd.Close()
					}
					return
				case op, ok := <-c.opC:
					if !ok {
						if c.fd != nil {
							_ = c.fd.Close()
						}
						return
					}
					op.C <- op.F()
				}
			}
		}()

		err := c.Do(func() error {
			fd, err := kvm.CreateVCPU(vm, slot)
			if err != nil {
				return fmt.Errorf("%w: slot %d: %w", ErrCreateVCPU, slot, err)
			}
			c.fd = fd

			mm, err := unix.Mmap(int(fd.Fd()), 0, mmsz,
				unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)

			if err != nil {
				return fmt.Errorf("%w: slot %d: %w", ErrMmapVCPU, slot, err)
			}
			c.mm = mm

			if err := cfg.Arch.SetupVCPU(slot, c.fd, c.State()); err != nil {
				return fmt.Errorf("%w: slot %d: %w", ErrSetupVCPU, slot, err)
			}

			if slot != 0 {
				if err := kvm.SetMPState(c.fd, &kvm.MPState{State: kvm.MPStateUninitialized}); err != nil {
					return fmt.Errorf("set mp state: slot %d: %w", slot, err)
				}
			}

			return nil
		})

		if err != nil {
			return nil, err
		}

		cpu[slot] = c
	}

	m := &VM{
		fd:                   vm,
		cpu:                  cpu,
		mem:                  mem,
		irqf:                 make(map[int]int),
		doneC:                make(chan struct{}),
		snapshotConfig:       cfg.SnapshotConfig,
		nestedVirtualization: cfg.NestedVirtualization,
		wakeC:                make(chan struct{}, 1),
		rtc:                  newRTCDevice(nil),
	}
	m.pauseCond = sync.NewCond(&m.pauseMu)
	if cfg.SerialIn != nil || cfg.SerialOut != nil {
		m.serial = newSerialDevice(cfg.SerialIn, cfg.SerialOut)
	}

	if cfg.MemoryBalancing {
		m.balloon = &virtio.BalloonDevice{
			MemorySize: uint64(cfg.MemSize), Minimum: uint64(cfg.MemoryMin),
			MemAt: m.memoryAt, Discard: m.discardBalloonPages,
		}
		found := false
		cfg.Devices = append([]virtio.DeviceConfig(nil), cfg.Devices...)
		for i, device := range cfg.Devices {
			if _, ok := device.(*virtio.BalloonDevice); ok {
				if found {
					return nil, errors.New("multiple balloon devices are unsupported")
				}
				cfg.Devices[i], found = m.balloon, true
			}
		}
		if !found {
			cfg.Devices = append(cfg.Devices, m.balloon)
		}
	}

	m.legacyVirtioIRQs = cfg.Snapshot != nil && !cfg.Snapshot.RTCIRQReserved
	m.mmio, err = mmio.NewBus(cfg.Devices, mmio.Config{
		LegacyIRQs:      m.legacyVirtioIRQs,
		NetworkActivity: m.networkActivity,
		MemAt: func(addr uint64, len int) ([]byte, error) {
			return m.memoryAt(addr, len)
		},

		Notify: func(irq int) error {
			if fd, ok := m.irqf[irq]; ok {
				if _, err := unix.Write(fd, []byte{1, 0, 0, 0, 0, 0, 0, 0}); err != nil {
					return err
				}
			}

			return nil
		},
	})

	if err != nil {
		return nil, fmt.Errorf("vm: create mmio bus: %w", err)
	}

	info := VMInfo{
		MemSize: len(m.mem),
		NumCPU:  len(m.cpu),
		Devices: m.mmio.Devices(),
	}

	// wire up device irqs
	for _, di := range info.Devices {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			panic(err)
		}

		err = kvm.IRQFD(m.fd, &kvm.IRQFDConfig{
			Fd:  uint32(fd),
			GSI: uint32(di.IRQ),
		})

		if err != nil {
			panic(err)
		}

		m.irqf[di.IRQ] = fd
	}

	// load memory
	if cfg.Snapshot != nil {
		if err := m.restoreSnapshot(cfg.Snapshot); err != nil {
			_ = m.Close()
			return nil, fmt.Errorf("restore snapshot: %w", err)
		}
		m.startNetworkWake()
		return m, nil
	}
	if err := cfg.Loader.LoadMemory(info, m.mem); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLoadMemory, err)
	}

	// load VCPUs
	for slot, c := range m.cpu {
		err := func() error {
			var (
				regs  kvm.Regs
				sregs kvm.Sregs
			)

			if err := kvm.GetRegs(c.fd, &regs); err != nil {
				return fmt.Errorf("get regs: %w", err)
			}

			if err := kvm.GetSregs(c.fd, &sregs); err != nil {
				return fmt.Errorf("get sregs: %w", err)
			}

			if err := cfg.Loader.LoadVCPU(info, slot, &regs, &sregs); err != nil {
				return err
			}

			if err := kvm.SetRegs(c.fd, &regs); err != nil {
				return fmt.Errorf("set regs: %w", err)
			}

			if err := kvm.SetSregs(c.fd, &sregs); err != nil {
				return fmt.Errorf("set sregs: %w", err)
			}

			return nil
		}()

		if err != nil {
			return nil, fmt.Errorf("%w: slot %d: %w", ErrLoadVCPU, slot, err)
		}
	}

	m.startNetworkWake()
	return m, nil
}

func (m *VM) Run(ctx context.Context) error {
	vmLogf(m, "run", "enter")
	m.snapshotMu.Lock()
	m.pauseMu.Lock()
	if m.running || m.runExited {
		m.pauseMu.Unlock()
		m.snapshotMu.Unlock()
		return errors.New("vmm: VM is already running")
	}
	m.running = true
	m.pauseMu.Unlock()
	m.snapshotMu.Unlock()
	defer func() {
		m.pauseMu.Lock()
		m.running = false
		m.runExited = true
		m.pauseCond.Broadcast()
		m.pauseMu.Unlock()
	}()
	select {
	case <-m.doneC:
		vmLogf(m, "run", "already closed before start")
		return ErrVMClosed

	default:
		break
	}

	requestExit := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.requestExitLocked()
	}

	go func() {
		select {
		case <-m.doneC:
			vmLogf(m, "run", "done channel closed; requesting immediate exit")
			requestExit()

		case <-ctx.Done():
			vmLogf(m, "run", "context canceled; requesting immediate exit")
			requestExit()
		}
	}()

	type vcpuResult struct {
		slot int
		err  error
	}

	runVCPU := func(slot int, c *vcpu) error {
		pendingIO := false
		for {
			if err := ctx.Err(); err != nil {
				return err
			}

			select {
			case <-c.shutdown:
				return ErrVMClosed
			default:
			}

			// KVM completes userspace IO/MMIO on the next KVM_RUN, before
			// honoring ImmediateExit. Do not snapshot mid-instruction.
			if !pendingIO {
				m.waitIfPaused()
			}
			// Close wakes paused CPUs to let their workers exit, not to enter
			// KVM with discarded RAM. Do not rely on ImmediateExit alone.
			if isShutdown(m.doneC) || isShutdown(c.shutdown) {
				return ErrVMClosed
			}

			err := kvm.Run(c.fd)
			pendingIO = false
			if err != nil {
				if err == unix.EINTR || err == unix.EAGAIN {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if isShutdown(c.shutdown) {
						return ErrVMClosed
					}

					// EAGAIN can happen during shutdown or while a VCPU is briefly idle.
					time.Sleep(time.Millisecond)
					continue
				}

				if err == unix.EBADF || err == unix.EINVAL {
					if isShutdown(c.shutdown) {
						return ErrVMClosed
					}
				}

				return fmt.Errorf("run vcpu: %w", err)
			}

			state := c.State()

			switch state.ExitReason {
			case kvm.ExitIO:
				xd := state.IOExitData()
				dataStart := int(xd.Offset)
				dataLen := int(xd.Size) * int(xd.Count)
				if dataStart < 0 || dataLen < 0 || dataStart+dataLen > len(c.mm) {
					return fmt.Errorf("vcpu io: invalid data window offset=%d len=%d", dataStart, dataLen)
				}
				if err := m.handleIO(xd, c.mm[dataStart:dataStart+dataLen]); err != nil {
					return fmt.Errorf("vcpu io: %w", err)
				}
				pendingIO = true
				if err := ctx.Err(); err != nil {
					return err
				}
				continue

			case kvm.ExitHLT:
				if err := ctx.Err(); err != nil {
					return err
				}
				// Both BSP and APs can otherwise spin hard in HLT exit loops.
				time.Sleep(time.Millisecond)
				continue

			case kvm.ExitAPResetHold:
				if err := ctx.Err(); err != nil {
					return err
				}
				// APs can sit in reset-hold until the BSP sends INIT/SIPI.
				// Avoid a tight userspace spin while waiting.
				time.Sleep(time.Millisecond)
				continue

			case kvm.ExitMMIO:
				xd := state.MMIOExitData()
				if _, err := m.mmio.HandleMMIO(xd.PhysAddr, xd.Data[:xd.Len], xd.IsWrite); err != nil {
					return fmt.Errorf("vcpu mmio: %w", err)
				}
				pendingIO = true
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}

			case kvm.ExitShutdown:
				return nil

			default:
				return fmt.Errorf("unexpected vmexit reason: %v", state.ExitReason)
			}
		}
	}

	errC := make(chan vcpuResult, len(m.cpu))

	for slot, c := range m.cpu {
		slot, c := slot, c
		go func() {
			errC <- vcpuResult{slot: slot, err: c.Do(func() error { return runVCPU(slot, c) })}
		}()
	}

	for {
		res := <-errC
		vmLogf(m, "run", "vcpu %d returned err=%v", res.slot, res.err)

		if res.slot != 0 {
			if res.err != nil && !errors.Is(res.err, context.Canceled) {
				requestExit()
				return fmt.Errorf("vcpu %d: %w", res.slot, res.err)
			}

			continue
		}

		requestExit()

		if res.err != nil && !errors.Is(res.err, context.Canceled) {
			vmLogf(m, "run", "bsp exit with error: %v", res.err)
			return res.err
		}

		if ctx.Err() != nil {
			vmLogf(m, "run", "exiting due to context cancel: %v", ctx.Err())
			return ctx.Err()
		}

		vmLogf(m, "run", "clean exit")
		return nil
	}
}

// Close stops the VM and releases its resources. It returns ErrVMClosed if the
// VM is already closed. Close closes the VCPUs and waits for them to stop. Then
// it closes the MMIO bus, which closes each of its devices in turn. Then the
// underlying VM fd is closed and the VM's memory is munmaped.
func (m *VM) Close() error {
	m.snapshotMu.Lock()
	defer func() {
		m.snapshotMu.Unlock()
		if m.wakeDone != nil {
			<-m.wakeDone
		}
	}()
	vmLogf(m, "close", "begin")
	m.mu.Lock()
	select {
	case <-m.doneC:
		m.mu.Unlock()
		vmLogf(m, "close", "already closed")
		return ErrVMClosed
	default:
		m.requestExitLocked()
		close(m.doneC)
		vmLogf(m, "close", "signaled immediate exit and closed done channel")
	}
	m.mu.Unlock()
	m.pauseMu.Lock()
	m.paused = false
	if m.pauseCond != nil {
		m.pauseCond.Broadcast()
	}
	m.pauseMu.Unlock()
	if m.mmio != nil {
		m.mmio.StopAccess()
	}
	m.releaseRAMGate()
	m.closeRAMFile()

	var (
		firstErr error
		hasErr   bool
	)

	if m.fd != nil {
		vmLogf(m, "close", "closing vm fd early")
		if err := m.fd.Close(); err != nil {
			if !hasErr {
				firstErr = fmt.Errorf("close vm fd: %w", err)
				hasErr = true
			}
		}
		m.fd = nil
	}

	for _, c := range m.cpu {
		if c == nil {
			continue
		}
		close(c.shutdown)
		vmLogf(m, "close", "signaled shutdown for vcpu tid=%d", atomic.LoadInt32(&c.tid))
		if tid := int(atomic.LoadInt32(&c.tid)); tid > 0 {
			_ = tgkill(unix.Getpid(), tid, unix.SIGURG)
		}
		// The worker owns its descriptor until it exits. ImmediateExit and
		// SIGURG interrupt KVM_RUN without racing File.Fd against File.Close.
	}

	for i, c := range m.cpu {
		if c == nil {
			continue
		}
		deadline := time.After(5 * time.Second)
		for {
			select {
			case <-c.doneC:
				c.fd = nil
				vmLogf(m, "close", "vcpu %d worker exited", i)
				goto vcpuClosed
			case <-time.After(100 * time.Millisecond):
				if tid := int(atomic.LoadInt32(&c.tid)); tid > 0 {
					_ = tgkill(unix.Getpid(), tid, unix.SIGURG)
				}
			case <-deadline:
				vmLogf(m, "close", "timeout waiting for vcpu %d worker exit", i)
				if !hasErr {
					firstErr = fmt.Errorf("timeout waiting for vcpu %d shutdown", i)
					hasErr = true
				}
				goto vcpuClosed
			}
		}
	vcpuClosed:
		c.stateMu.Lock()
		if c.mm != nil {
			if err := unix.Munmap(c.mm); err != nil {
				if !hasErr {
					firstErr = fmt.Errorf("unmap vcpu memory: %w", err)
					hasErr = true
				}
			}
			c.mm = nil
		}
		c.stateMu.Unlock()
	}

	if m.fd != nil {
		vmLogf(m, "close", "closing vm fd")
		if err := m.fd.Close(); err != nil {
			if !hasErr {
				firstErr = fmt.Errorf("close vm fd: %w", err)
				hasErr = true
			}
		}
		m.fd = nil
	}

	if m.mmio != nil {
		vmLogf(m, "close", "closing mmio bus")
		if err := m.mmio.Close(); err != nil {
			if !hasErr {
				firstErr = fmt.Errorf("close mmio: %w", err)
				hasErr = true
			}
		}
	}
	for _, fd := range m.irqf {
		if fd > 0 {
			_ = unix.Close(int(fd))
		}
	}
	m.irqf = nil
	vmLogf(m, "close", "closed irqfds")

	if m.serial != nil {
		if err := m.serial.Close(); err != nil {
			if !hasErr {
				firstErr = fmt.Errorf("close serial: %w", err)
				hasErr = true
			}
		}
		m.serial = nil
	}

	if m.mem != nil {
		vmLogf(m, "close", "unmapping guest memory")
		if err := unix.Munmap(m.mem); err != nil {
			if !hasErr {
				firstErr = fmt.Errorf("unmap memory: %w", err)
				hasErr = true
			}
		}
		m.mem = nil
	}

	if firstErr != nil {
		vmLogf(m, "close", "complete with error: %v", firstErr)
		return firstErr
	}
	vmLogf(m, "close", "complete")
	return nil
}

func isShutdown(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (m *VM) requestExitLocked() {
	for _, c := range m.cpu {
		if c == nil {
			continue
		}
		tid := int(atomic.LoadInt32(&c.tid))
		c.stateMu.Lock()
		if c.mm == nil {
			c.stateMu.Unlock()
			if tid > 0 {
				_ = tgkill(unix.Getpid(), tid, unix.SIGURG)
			}
			continue
		}
		(*kvm.VCPUState)(unsafe.Pointer(&c.mm[0])).ImmediateExit = 1
		c.stateMu.Unlock()
		if tid > 0 {
			_ = tgkill(unix.Getpid(), tid, unix.SIGURG)
		}
	}
}

func (m *VM) clearImmediateExitLocked() {
	for _, c := range m.cpu {
		if c == nil {
			continue
		}
		c.stateMu.Lock()
		if c.mm == nil {
			c.stateMu.Unlock()
			continue
		}
		(*kvm.VCPUState)(unsafe.Pointer(&c.mm[0])).ImmediateExit = 0
		c.stateMu.Unlock()
	}
}

// ThreadIDs returns current host thread IDs used by the VM's VCPU workers.
type VMSnapshotCPU struct {
	Regs     kvm.Regs
	Sregs    kvm.Sregs
	FPU      kvm.FPU
	MP       kvm.MPState
	Hardware *kvm.CPUState
}

type VMSnapshot struct {
	Magic           string
	Version         int
	CreatedAt       time.Time
	Config          SnapshotConfig
	Mem             []byte
	CPU             []VMSnapshotCPU
	DeviceState     []mmio.DeviceState
	Architecture    string
	Hardware        *kvm.VMState
	StorageDir      string
	Storage         []mmio.StorageState
	Serial          *SerialState
	PCIConfigAddr   uint32
	ProtectedMemory bool // retain sensitive-injection restrictions after restore
	RTCIRQReserved  bool // false in older checkpoints whose virtio devices use IRQ 8
}

// ReadSnapshot decodes a snapshot file, transparently supporting both legacy
// uncompressed snapshots and gzip-compressed snapshots.
func ReadSnapshot(path string) (*VMSnapshot, error) {
	return readSnapshot(path, nil)
}

// SnapshotOptions selects an operation-scoped plaintext exception. It never
// changes future VM persistence policy or skips encrypted-file authentication.
type SnapshotOptions struct {
	NoEncryption bool
}

// ReadSnapshotWithOptions enforces the restore input policy. ReadSnapshot is
// retained for format-independent inspection of legacy and encrypted files.
func ReadSnapshotWithOptions(path string, options SnapshotOptions) (*VMSnapshot, error) {
	return readSnapshot(path, &options)
}

func readSnapshot(path string, options *SnapshotOptions) (*VMSnapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read snapshot: %w", err)
	}
	defer f.Close()

	var r io.Reader
	if options == nil {
		r, err = memorycrypt.Default.Reader(f, false)
	} else {
		r, err = memorycrypt.Default.RestoreReader(f, options.NoEncryption)
	}
	if err != nil {
		return nil, fmt.Errorf("decrypt snapshot: %w", err)
	}
	state, err := decodeSnapshot(r)
	if err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	if options != nil && !memorycrypt.IsEncryptedReader(r) && state.ProtectedMemory {
		clear(state.Mem)
		return nil, errors.New("protected memory cannot be restored from a plaintext snapshot")
	}
	return state, nil
}

func decodeSnapshot(r io.Reader) (*VMSnapshot, error) {
	br := bufio.NewReader(r)
	header, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	var decodeR io.Reader = br
	if len(header) == 2 && header[0] == 0x1f && header[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		decodeR = zr
	}

	var state VMSnapshot
	if err := gob.NewDecoder(decodeR).Decode(&state); err != nil {
		return nil, err
	}
	// gzip.Close does not verify an unread trailer. Drain to validate CRC and
	// truncation even when gob decoded its value before the compressed EOF.
	if _, err := io.Copy(io.Discard, decodeR); err != nil {
		return nil, err
	}
	if state.Magic != snapshotMagic {
		return nil, fmt.Errorf("snapshot magic mismatch: %q", state.Magic)
	}
	if state.Version == 0 {
		state.Version = 1
	}
	state.Config = state.Config.withVMDefaults(len(state.Mem), len(state.CPU))
	return &state, nil
}

// PauseOptions enables optional disk-backed RAM and network-triggered resume.
type PauseOptions struct {
	ToDisk        bool
	WakeOnNetwork bool
	NoEncryption  bool
}

// Pause stops CPUs, retaining RAM by default. Options can enable disk-backed RAM
// or network wake independently. Repeated calls never disable existing options.
func (m *VM) Pause(options ...PauseOptions) error {
	if m == nil {
		return ErrVMClosed
	}
	if len(options) > 1 {
		return errors.New("Pause accepts at most one options value")
	}
	var opts PauseOptions
	if len(options) == 1 {
		opts = options[0]
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	return m.pauseWithOptions(opts)
}

// SpillPausedRAM upgrades an existing pause without re-pausing a VM that woke
// on network traffic while the caller was checking its state.
func (m *VM) SpillPausedRAM() (bool, error) {
	if m == nil {
		return false, ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if isShutdown(m.doneC) {
		return false, ErrVMClosed
	}
	if !m.IsPaused() {
		return false, nil
	}
	return true, m.pauseWithOptions(PauseOptions{ToDisk: true})
}

// SetPausedNetworkWake changes wake policy without pausing a running VM.
func (m *VM) SetPausedNetworkWake(enabled bool) error {
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if !m.IsPaused() {
		return nil
	}
	if enabled {
		return m.pauseWithOptions(PauseOptions{WakeOnNetwork: true})
	}
	m.wakeArmed.Store(false)
	m.wakeRequested.Store(false)
	m.wakeEnabled = false
	return nil
}

func (m *VM) pauseWithOptions(opts PauseOptions) error {
	if opts.NoEncryption && !opts.ToDisk {
		return errors.New("no_encryption requires a disk-backed pause")
	}
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	if opts.WakeOnNetwork && !m.wakeEnabled {
		m.wakeRequested.Store(false)
		m.wakeArmed.Store(true)
		m.wakeEnabled = true
	}
	// A packet can have reached the gate just before Pause began. Check on
	// failures too, since a failed spill still leaves the CPUs paused.
	defer func() {
		if m.wakeEnabled && m.networkPending.Load() != 0 {
			m.wakeRequested.Store(true)
			m.signalNetworkWake()
		}
	}()
	if err := m.pause(); err != nil {
		return err
	}
	if opts.ToDisk {
		return m.spillRAMWithOptions(opts.NoEncryption)
	}
	return nil
}

func (m *VM) pause() error {
	if m == nil || isShutdown(m.doneC) {
		return ErrVMClosed
	}

	m.pauseMu.Lock()
	if m.paused {
		for m.running && m.pausedCPU < len(m.cpu) {
			m.pauseCond.Wait()
		}
		m.pauseMu.Unlock()
		return nil
	}
	m.paused = true
	m.pauseMu.Unlock()

	m.mu.Lock()
	m.requestExitLocked()
	m.mu.Unlock()

	m.pauseMu.Lock()
	for m.running && m.pausedCPU < len(m.cpu) {
		m.pauseCond.Wait()
	}
	m.pauseMu.Unlock()
	return nil
}

// IsPaused reports the current CPU pause state, including network-triggered resumes.
func (m *VM) IsPaused() bool {
	if m == nil {
		return false
	}
	m.pauseMu.Lock()
	defer m.pauseMu.Unlock()
	return m.paused
}

func (m *VM) Resume() error {
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	return m.resumeRAM()
}

func (m *VM) resume() error {
	if m == nil || isShutdown(m.doneC) {
		return ErrVMClosed
	}

	m.pauseMu.Lock()
	if !m.paused {
		m.pauseMu.Unlock()
		return nil
	}
	m.paused = false
	m.clearImmediateExitLocked()
	m.pauseMu.Unlock()
	if m.pauseCond != nil {
		m.pauseCond.Broadcast()
	}
	return nil
}

func (m *VM) waitIfPaused() {
	if m == nil {
		return
	}
	m.pauseMu.Lock()
	counted := false
	for m.paused {
		if !counted {
			m.pausedCPU++
			counted = true
			if m.pauseCond != nil {
				m.pauseCond.Broadcast()
			}
		}
		m.pauseCond.Wait()
	}
	if counted {
		m.pausedCPU--
		if m.pauseCond != nil {
			m.pauseCond.Broadcast()
		}
	}
	m.pauseMu.Unlock()
}

func (m *VM) SaveState(path string, options ...SnapshotOptions) error {
	if len(options) > 1 {
		return errors.New("SaveState accepts at most one options value")
	}
	var opts SnapshotOptions
	if len(options) == 1 {
		opts = options[0]
	}
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	return m.saveSnapshotWithOptions(path, opts)
}

func (m *VM) RestoreState(path string, options ...SnapshotOptions) error {
	if len(options) > 1 {
		return errors.New("RestoreState accepts at most one options value")
	}
	var opts SnapshotOptions
	if len(options) == 1 {
		opts = options[0]
	}
	if m == nil {
		return ErrVMClosed
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if m.memoryOnly && (opts.NoEncryption || !memorycrypt.Default.Configured()) {
		return errors.New("protected memory cannot be replaced from a plaintext snapshot")
	}
	if isShutdown(m.doneC) {
		return ErrVMClosed
	}
	state, err := ReadSnapshotWithOptions(path, opts)
	if err != nil {
		return err
	}
	return m.restoreSnapshot(state)
}

func (m *VM) ThreadIDs() []int {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]int, 0, len(m.cpu))
	for _, c := range m.cpu {
		if c == nil {
			continue
		}
		tid := int(atomic.LoadInt32(&c.tid))
		if tid > 0 {
			ids = append(ids, tid)
		}
	}
	return ids
}

func (c *vcpu) State() *kvm.VCPUState {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.mm == nil {
		return nil
	}
	return (*kvm.VCPUState)(unsafe.Pointer(&c.mm[0]))
}

// Do runs f on the VCPU's thread and returns its result. Calls are serialized.
func (c *vcpu) Do(f func() error) error {
	select {
	case <-c.shutdown:
		return ErrVMClosed
	default:
	}

	op := vcpuOp{f, make(chan error, 1)}
	select {
	case <-c.shutdown:
		return ErrVMClosed
	case c.opC <- op:
	}

	select {
	case <-c.shutdown:
		return ErrVMClosed
	case err := <-op.C:
		return err
	}
}

func (cfg Config) validate() error {
	if cfg.NestedVirtualization && cfg.Snapshot != nil {
		return errors.New("nested virtualization cannot be enabled when restoring a snapshot")
	}
	if cfg.NumCPU < NumCPUMin {
		return fmt.Errorf("number of cpus must be at least %d", NumCPUMin)
	}

	if pgsz := os.Getpagesize(); cfg.MemSize%pgsz != 0 {
		return fmt.Errorf("memory size must be a multiple of the host page size (%d)", pgsz)
	}

	if cfg.MemSize < MemSizeMin {
		return fmt.Errorf("memory is too small: %d < %d", cfg.MemSize, MemSizeMin)
	}

	if cfg.MemSize > MemSizeMax {
		return fmt.Errorf("memory is too large: %d > %d", cfg.MemSize, MemSizeMax)
	}
	if cfg.MemoryBalancing {
		if os.Getpagesize() != virtio.BalloonPageSize {
			return errors.New("memory balancing requires 4 KiB host pages")
		}
		if cfg.MemoryMin <= 0 || cfg.MemoryMin > cfg.MemSize || cfg.MemoryMin%virtio.BalloonPageSize != 0 {
			return errors.New("minimum memory must be page aligned, positive and no larger than configured memory")
		}
	} else if cfg.MemoryMin != 0 {
		return errors.New("minimum memory requires memory balancing")
	}

	if cfg.Loader == nil && cfg.Snapshot == nil {
		return errors.New("loader is not set")
	}
	if cfg.Snapshot != nil {
		if err := cfg.Snapshot.ValidateRestore(); err != nil {
			return err
		}
	}

	return nil
}

func (cfg Config) withDefaults() Config {
	if cfg.NumCPU == 0 {
		cfg.NumCPU = NumCPUDefault
	}

	if cfg.MemSize == 0 {
		cfg.MemSize = MemSizeDefault
	}
	if cfg.MemoryBalancing && cfg.MemoryMin == 0 {
		cfg.MemoryMin = (cfg.MemSize / 2 / virtio.BalloonPageSize) * virtio.BalloonPageSize
	}

	return cfg
}
