//go:build linux

package vmm

import (
	"encoding/binary"
	"reflect"
	"testing"

	"kube-vm/kvm"
)

func TestACPIPowerButtonSCI(t *testing.T) {
	var lines [][2]uint32
	pm := &acpiPM{setIRQ: func(irq, level uint32) error {
		lines = append(lines, [2]uint32{irq, level})
		return nil
	}}

	if err := pm.pressPowerButton(); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Fatalf("SCI asserted before enable: %v", lines)
	}

	enable := []byte{0, 1}
	if handled, err := pm.handleIO(&kvm.IOExitData{IsOut: true, Size: 2, Port: acpiPM1EventBase + 2}, enable, func() {}); !handled || err != nil {
		t.Fatalf("write PM1 enable: handled=%t err=%v", handled, err)
	}
	if !reflect.DeepEqual(lines, [][2]uint32{{acpiSCI, 1}}) {
		t.Fatalf("SCI transitions = %v, want assert", lines)
	}

	status := make([]byte, 2)
	if handled, err := pm.handleIO(&kvm.IOExitData{Size: 2, Port: acpiPM1EventBase}, status, func() {}); !handled || err != nil {
		t.Fatalf("read PM1 status: handled=%t err=%v", handled, err)
	}
	if got := binary.LittleEndian.Uint16(status); got&acpiPowerButton == 0 {
		t.Fatalf("power-button status = %#x, want bit %#x", got, acpiPowerButton)
	}

	clear := []byte{0, 1}
	if handled, err := pm.handleIO(&kvm.IOExitData{IsOut: true, Size: 2, Port: acpiPM1EventBase}, clear, func() {}); !handled || err != nil {
		t.Fatalf("clear PM1 status: handled=%t err=%v", handled, err)
	}
	if !reflect.DeepEqual(lines, [][2]uint32{{acpiSCI, 1}, {acpiSCI, 0}}) {
		t.Fatalf("SCI transitions = %v, want assert then deassert", lines)
	}
}

func TestACPIS5TriggersPowerOff(t *testing.T) {
	pm := &acpiPM{setIRQ: func(uint32, uint32) error { return nil }}
	powerOff := false
	control := make([]byte, 2)
	binary.LittleEndian.PutUint16(control, acpiSleepTypeS5|acpiSleepEnable)
	handled, err := pm.handleIO(&kvm.IOExitData{IsOut: true, Size: 2, Port: acpiPM1ControlBase}, control, func() {
		powerOff = true
	})
	if err != nil || !handled {
		t.Fatalf("write S5 control: handled=%t err=%v", handled, err)
	}
	if !powerOff {
		t.Fatal("S5 sleep-enable did not request VM poweroff")
	}
}
