//go:build linux

package vmm

import (
	"fmt"
	"sync"

	"kube-vm/kvm"
)

const (
	acpiPM1EventBase   = uint16(0x0400)
	acpiPM1ControlBase = uint16(0x0404)
	acpiSCI            = uint32(9)
	acpiPowerButton    = uint16(1 << 8)
	acpiSleepEnable    = uint16(1 << 13)
	acpiSleepTypeMask  = uint16(7 << 10)
	acpiSleepTypeS5    = uint16(5 << 10)
)

type ACPIState struct {
	PM1Status  uint16
	PM1Enable  uint16
	PM1Control uint16
}

type acpiPM struct {
	mu        sync.Mutex
	setIRQ    func(irq, level uint32) error
	status    uint16
	enable    uint16
	control   uint16
	sciActive bool
}

func newACPIPM(vm *kvm.VM) *acpiPM {
	return &acpiPM{
		setIRQ: func(irq, level uint32) error { return kvm.SetIRQLine(vm, irq, level) },
	}
}

func (p *acpiPM) pressPowerButton() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status |= acpiPowerButton
	return p.updateSCI()
}

func (p *acpiPM) handleIO(xd *kvm.IOExitData, data []byte, powerOff func()) (bool, error) {
	if len(data) == 0 || (xd.Size != 1 && xd.Size != 2 && xd.Size != 4) {
		return false, nil
	}
	port := xd.Port
	lastPort := port + uint16(len(data)-1)
	if !ioRangeOverlaps(port, lastPort, acpiPM1EventBase, acpiPM1EventBase+3) &&
		!ioRangeOverlaps(port, lastPort, acpiPM1ControlBase, acpiPM1ControlBase+1) {
		return false, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range data {
		current := port + uint16(i)
		switch {
		case current >= acpiPM1EventBase && current < acpiPM1EventBase+2:
			shift := uint((current - acpiPM1EventBase) * 8)
			if xd.IsOut {
				p.status &^= uint16(data[i]) << shift
			} else {
				data[i] = byte(p.status >> shift)
			}
		case current >= acpiPM1EventBase+2 && current < acpiPM1EventBase+4:
			shift := uint((current - acpiPM1EventBase - 2) * 8)
			if xd.IsOut {
				mask := uint16(0xff) << shift
				p.enable = (p.enable &^ mask) | uint16(data[i])<<shift
			} else {
				data[i] = byte(p.enable >> shift)
			}
		case current >= acpiPM1ControlBase && current < acpiPM1ControlBase+2:
			shift := uint((current - acpiPM1ControlBase) * 8)
			if xd.IsOut {
				mask := uint16(0xff) << shift
				p.control = (p.control &^ mask) | uint16(data[i])<<shift
			} else {
				data[i] = byte(p.control >> shift)
			}
		}
	}
	if xd.IsOut {
		if err := p.updateSCI(); err != nil {
			return true, err
		}
		if p.control&acpiSleepEnable != 0 && p.control&acpiSleepTypeMask == acpiSleepTypeS5 {
			powerOff()
		}
	}
	return true, nil
}

func ioRangeOverlaps(start, end, otherStart, otherEnd uint16) bool {
	return start <= otherEnd && end >= otherStart
}

func (p *acpiPM) updateSCI() error {
	active := p.status&p.enable&acpiPowerButton != 0
	if active == p.sciActive {
		return nil
	}
	level := uint32(0)
	if active {
		level = 1
	}
	if err := p.setIRQ(acpiSCI, level); err != nil {
		return fmt.Errorf("set ACPI SCI line: %w", err)
	}
	p.sciActive = active
	return nil
}

func (p *acpiPM) snapshot() ACPIState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return ACPIState{PM1Status: p.status, PM1Enable: p.enable, PM1Control: p.control}
}

func (p *acpiPM) restore(state ACPIState) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status, p.enable, p.control = state.PM1Status, state.PM1Enable, state.PM1Control
	p.sciActive = !(p.status&p.enable&acpiPowerButton != 0)
	return p.updateSCI()
}
