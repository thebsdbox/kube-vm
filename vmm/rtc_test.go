package vmm

import (
	"testing"
	"time"

	"kube-vm/kvm"
)

func rtcRead(t *testing.T, vm *VM, reg byte) byte {
	t.Helper()
	if err := vm.handleIO(&kvm.IOExitData{IsOut: true, Size: 1, Port: rtcIndexPort, Count: 1}, []byte{reg | 0x80}); err != nil {
		t.Fatal(err)
	}
	buf := []byte{0}
	if err := vm.handleIO(&kvm.IOExitData{IsOut: false, Size: 1, Port: rtcDataPort, Count: 1}, buf); err != nil {
		t.Fatal(err)
	}
	return buf[0]
}

func rtcWrite(t *testing.T, vm *VM, reg, value byte) {
	t.Helper()
	if err := vm.handleIO(&kvm.IOExitData{IsOut: true, Size: 1, Port: rtcIndexPort, Count: 1}, []byte{reg}); err != nil {
		t.Fatal(err)
	}
	if err := vm.handleIO(&kvm.IOExitData{IsOut: true, Size: 1, Port: rtcDataPort, Count: 1}, []byte{value}); err != nil {
		t.Fatal(err)
	}
}

func TestRTCReportsHostTimeInBCD(t *testing.T) {
	now := time.Date(2026, time.November, 24, 15, 17, 35, 0, time.UTC)
	vm := &VM{rtc: newRTCDevice(func() time.Time { return now })}

	want := map[byte]byte{
		rtcSeconds: 0x35, rtcMinutes: 0x17, rtcHours: 0x15, rtcWeekday: 0x03,
		rtcMonthDay: 0x24, rtcMonth: 0x11, rtcYear: 0x26, rtcCentury: 0x20,
	}
	for reg, v := range want {
		if got := rtcRead(t, vm, reg); got != v {
			t.Errorf("register %#x = %#x, want %#x", reg, got, v)
		}
	}
	if got := rtcRead(t, vm, rtcRegA); got&rtcRegAUIP != 0 {
		t.Errorf("register A reports update in progress: %#x", got)
	}
	if got := rtcRead(t, vm, rtcRegB); got&rtcRegB24Hour == 0 || got&rtcRegBBinary != 0 {
		t.Errorf("register B = %#x, want 24-hour BCD mode", got)
	}
	if got := rtcRead(t, vm, rtcRegD); got&rtcRegDVRT == 0 {
		t.Errorf("register D = %#x, want valid RAM and time", got)
	}
}

func TestRTCBinaryAnd12HourModes(t *testing.T) {
	now := time.Date(2026, time.November, 24, 15, 17, 35, 0, time.UTC)
	vm := &VM{rtc: newRTCDevice(func() time.Time { return now })}

	rtcWrite(t, vm, rtcRegB, rtcRegBBinary)
	if got := rtcRead(t, vm, rtcHours); got != 3|rtcHourPM {
		t.Errorf("12-hour binary hours = %#x, want %#x", got, 3|rtcHourPM)
	}
	if got := rtcRead(t, vm, rtcYear); got != 26 {
		t.Errorf("binary year = %d, want 26", got)
	}
}

func TestRTCGuestSetTimeAdvancesWithHost(t *testing.T) {
	now := time.Date(2026, time.November, 24, 15, 17, 35, 0, time.UTC)
	vm := &VM{rtc: newRTCDevice(func() time.Time { return now })}

	rtcWrite(t, vm, rtcRegB, rtcRegBSet|rtcRegB24Hour)
	for reg, v := range map[byte]byte{
		rtcSeconds: 0x00, rtcMinutes: 0x30, rtcHours: 0x08,
		rtcMonthDay: 0x01, rtcMonth: 0x01, rtcYear: 0x27, rtcCentury: 0x20,
	} {
		rtcWrite(t, vm, reg, v)
	}
	rtcWrite(t, vm, rtcRegB, rtcRegB24Hour)

	now = now.Add(90 * time.Second)
	want := map[byte]byte{rtcSeconds: 0x30, rtcMinutes: 0x31, rtcHours: 0x08, rtcMonthDay: 0x01, rtcMonth: 0x01, rtcYear: 0x27}
	for reg, v := range want {
		if got := rtcRead(t, vm, reg); got != v {
			t.Errorf("register %#x = %#x, want %#x", reg, got, v)
		}
	}
}
