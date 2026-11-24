//go:build linux

package arch

import (
	"fmt"
	"os"
	"slices"
	"unsafe"

	"kube-vm/kvm"
)

type Arch struct {
	supportedCPUID       []kvm.CPUIDEntry2
	numCPU               int
	nestedVirtualization bool
}

const (
	MMIOHoleAddr      = 0x0d0000000
	AfterMMIOHoleAddr = 0x100000000
)

func New(kfd *os.File, nestedVirtualization bool) (*Arch, error) {
	supp, err := kvm.GetSupportedCPUID(kfd)
	if err != nil {
		return nil, err
	}
	if nestedVirtualization {
		if _, err := nestedVirtualizationFeature(supp); err != nil {
			return nil, err
		}
	}

	a := Arch{
		supportedCPUID:       supp,
		numCPU:               1,
		nestedVirtualization: nestedVirtualization,
	}

	return &a, nil
}

func nestedVirtualizationFeature(cpuid []kvm.CPUIDEntry2) (uint32, error) {
	var vmx, svm bool
	for _, entry := range cpuid {
		switch entry.Function {
		case 1:
			vmx = vmx || entry.ECX&(1<<5) != 0
		case 0x80000001:
			svm = svm || entry.ECX&(1<<2) != 0
		}
	}
	switch {
	case vmx && svm:
		return 0, fmt.Errorf("host KVM reports both VMX and SVM; nested virtualization requires one consistent CPU vendor")
	case vmx:
		return 1 << 5, nil
	case svm:
		return 1 << 2, nil
	default:
		return 0, fmt.Errorf("host KVM does not expose nested VMX or SVM; enable nested virtualization in host KVM")
	}
}

func configureNestedCPUID(cpuid []kvm.CPUIDEntry2, enabled bool) ([]kvm.CPUIDEntry2, error) {
	feature := uint32(0)
	if enabled {
		var err error
		feature, err = nestedVirtualizationFeature(cpuid)
		if err != nil {
			return nil, err
		}
	}
	configured := slices.Clone(cpuid)
	for i := range configured {
		switch configured[i].Function {
		case 1:
			if feature != 1<<5 {
				configured[i].ECX &^= 1 << 5
			}
		case 0x80000001:
			if feature != 1<<2 {
				configured[i].ECX &^= 1 << 2
			}
		}
	}
	return configured, nil
}

func (a *Arch) SetNumCPU(n int) {
	if n > 0 {
		a.numCPU = n
	}
}

func (*Arch) SetupVM(vm *kvm.VM) error {
	if err := kvm.CreateIRQChip(vm); err != nil {
		return err
	}

	if err := kvm.CreatePIT2(vm, &kvm.PITConfig{}); err != nil {
		return err
	}

	return nil
}

// SetupMemory partitions mem into regions. If mem is larger than 3G, it is
// split into two regions with a 1G hole for mmio devies at MMIOHoleAddr.
func (*Arch) SetupMemory(mem []byte) ([]kvm.UserspaceMemoryRegion, error) {
	rr := []kvm.UserspaceMemoryRegion{
		{
			Slot:          0,
			GuestPhysAddr: 0,
			MemorySize:    uint64(cap(mem)),
			UserspaceAddr: uint64(uintptr(unsafe.Pointer(&mem[0]))),
		},
	}

	if cap(mem) > MMIOHoleAddr {
		rr = []kvm.UserspaceMemoryRegion{
			{
				Slot:          0,
				GuestPhysAddr: 0,
				MemorySize:    MMIOHoleAddr,
				UserspaceAddr: uint64(uintptr(unsafe.Pointer(&mem[0]))),
			},
			{
				Slot:          1,
				GuestPhysAddr: AfterMMIOHoleAddr,
				MemorySize:    uint64(cap(mem) - MMIOHoleAddr),
				UserspaceAddr: uint64(uintptr(unsafe.Pointer(&mem[MMIOHoleAddr]))),
			},
		}
	}

	return rr, nil
}

// SetupVCPU sets the VCPU's cpuid to the default cpuid supported by KVM.
func (a *Arch) SetupVCPU(slot int, vcpu *kvm.VCPU, state *kvm.VCPUState) error {
	cpuid, err := configureNestedCPUID(a.supportedCPUID, a.nestedVirtualization)
	if err != nil {
		return err
	}
	// FIX: these came from kvmtool, i don't fully understand them yet
	// FIX: what do other kvm clients do?
	for _, e := range cpuid {
		switch e.Function {
		case 1:
			// Update only the initial APIC ID field (EBX[31:24]).
			e.EBX &^= uint32(0xff << 24)
			e.EBX |= uint32(slot&0xff) << 24

			// Advertise logical processor count in EBX[23:16].
			logical := a.numCPU
			if logical > 0xff {
				logical = 0xff
			}

			e.EBX &^= uint32(0xff << 16)
			e.EBX |= uint32(logical&0xff) << 16

			// 	Set X86_FEATURE_HYPERVISOR
			if e.Index == 0 {
				e.ECX |= (1 << 31)
			}

		// CPUID topology leaves: ensure each VCPU reports a unique x2APIC ID.
		case 0x0b, 0x1f:
			e.EDX = uint32(slot)

		// AMD extended topology leaf: EAX is the extended APIC ID.
		case 0x8000001e:
			e.EAX = uint32(slot)

		case 0x0d:
			// KVM exports the standard user XSAVE layout. Do not advertise
			// supervisor components/nested XSAVES state we cannot migrate.
			if e.Index == 1 {
				e.EAX &^= 1 << 3 // XSAVES/XRSTORS
				e.ECX, e.EDX = 0, 0
			} else if e.Index >= 2 && e.ECX&1 != 0 {
				continue
			}

		// 	Clear X86_FEATURE_EPB
		// https://github.com/torvalds/linux/blob/master/Documentation/admin-guide/pm/intel_epb.rst

		case 6:
			e.ECX &= ^uint32(1 << 3)
		}

		cpuid = append(cpuid, e)
	}

	if err := kvm.SetCPUID2(vcpu, cpuid); err != nil {
		return err
	}

	const msrIA32MiscEnable = 0x1a0
	const msrIA32MiscEnableFastString = 1 << 0
	msrs := []kvm.MSREntry{
		{
			Index: msrIA32MiscEnable,
			Data:  msrIA32MiscEnableFastString,
		},
	}

	return kvm.SetMSRs(vcpu, msrs)
}
