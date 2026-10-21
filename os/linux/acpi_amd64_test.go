//go:build linux && amd64

package linux

import (
	"encoding/binary"
	"testing"
)

func TestInstallACPITables(t *testing.T) {
	mem := make([]byte, 1<<20)
	if err := installACPITables(mem, 2); err != nil {
		t.Fatal(err)
	}
	rsdp := mem[acpiRSDPAddr : acpiRSDPAddr+20]
	if string(rsdp[:8]) != "RSD PTR " || sumBytes(rsdp) != 0 {
		t.Fatalf("invalid RSDP: %x", rsdp)
	}
	if got := binary.LittleEndian.Uint32(rsdp[16:20]); got != acpiRSDTAddr {
		t.Fatalf("RSDT address = %#x, want %#x", got, acpiRSDTAddr)
	}

	rsdt := mem[acpiRSDTAddr : acpiRSDTAddr+44]
	if string(rsdt[:4]) != "RSDT" || sumBytes(rsdt) != 0 {
		t.Fatalf("invalid RSDT: %x", rsdt)
	}
	if got := binary.LittleEndian.Uint32(rsdt[36:40]); got != acpiFADTAddr {
		t.Fatalf("FADT address = %#x, want %#x", got, acpiFADTAddr)
	}
	if got := binary.LittleEndian.Uint32(rsdt[40:44]); got != acpiMADTAddr {
		t.Fatalf("MADT address = %#x, want %#x", got, acpiMADTAddr)
	}
	fadt := mem[acpiFADTAddr : acpiFADTAddr+116]
	if string(fadt[:4]) != "FACP" || sumBytes(fadt) != 0 {
		t.Fatalf("invalid FADT: %x", fadt[:36])
	}
	if got := binary.LittleEndian.Uint32(fadt[40:44]); got != acpiDSDTAddr {
		t.Fatalf("DSDT address = %#x, want %#x", got, acpiDSDTAddr)
	}
	if got := binary.LittleEndian.Uint16(fadt[46:48]); got != acpiSCIIRQ {
		t.Fatalf("SCI IRQ = %d, want %d", got, acpiSCIIRQ)
	}
	if got := binary.LittleEndian.Uint32(fadt[56:60]); got != acpiPM1EventPort {
		t.Fatalf("PM1 event port = %#x, want %#x", got, acpiPM1EventPort)
	}

	madt := mem[acpiMADTAddr : acpiMADTAddr+int(binary.LittleEndian.Uint32(mem[acpiMADTAddr+4:acpiMADTAddr+8]))]
	if string(madt[:4]) != "APIC" || sumBytes(madt) != 0 {
		t.Fatalf("invalid MADT: %x", madt)
	}
	if got := binary.LittleEndian.Uint32(madt[36:40]); got != defaultLAPICAddr {
		t.Fatalf("local APIC address = %#x, want %#x", got, defaultLAPICAddr)
	}
	if got := binary.LittleEndian.Uint32(madt[40:44]); got&1 == 0 {
		t.Fatalf("MADT PCAT_COMPAT flag not set: %#x", got)
	}
	entries := madt[44:]
	if len(entries) != 2*8 {
		t.Fatalf("MADT entry bytes = %d, want %d", len(entries), 2*8)
	}
	for cpu := 0; cpu < 2; cpu++ {
		entry := entries[cpu*8 : (cpu+1)*8]
		if entry[0] != 0 || entry[1] != 8 || entry[2] != byte(cpu) || entry[3] != byte(cpu) || binary.LittleEndian.Uint32(entry[4:8]) != 1 {
			t.Fatalf("invalid LAPIC entry for CPU %d: %x", cpu, entry)
		}
	}

	dsdt := mem[acpiDSDTAddr : acpiDSDTAddr+int(binary.LittleEndian.Uint32(mem[acpiDSDTAddr+4:acpiDSDTAddr+8]))]
	if string(dsdt[:4]) != "DSDT" || sumBytes(dsdt) != 0 {
		t.Fatalf("invalid DSDT: %x", dsdt)
	}
	if got := dsdt[36+13]; got != 0x16 {
		t.Fatalf("AML _SB scope package length = %#x, want 0x16", got)
	}
	if got := dsdt[36+20]; got != 0x0f {
		t.Fatalf("AML PWRB device package length = %#x, want 0x0f", got)
	}
	const powerButtonHIDOffset = 36 + 12 + 6 + 1 + 1 + 4 + 1 + 4 + 1
	if got := dsdt[powerButtonHIDOffset : powerButtonHIDOffset+5]; string(got) != string([]byte{0x0c, 0x41, 0xd0, 0x0c, 0x0c}) {
		t.Fatalf("power-button _HID EISA ID encoding = %x", got)
	}
}

func TestInstallACPITablesRejectsInvalidCPUCount(t *testing.T) {
	for _, cpuCount := range []int{0, 256} {
		if err := installACPITables(make([]byte, 1<<20), cpuCount); err == nil {
			t.Errorf("accepted CPU count %d", cpuCount)
		}
	}
}

func TestBootParamsACPIAddressRoundTrip(t *testing.T) {
	params := BootParams{AcpiRsdpAddr: acpiRSDPAddr}
	data, err := params.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint64(data[0x70:0x78]); got != acpiRSDPAddr {
		t.Fatalf("boot protocol RSDP pointer = %#x, want %#x", got, acpiRSDPAddr)
	}
	var decoded BootParams
	if err := decoded.UnmarshalBinary(data); err != nil {
		t.Fatal(err)
	}
	if decoded.AcpiRsdpAddr != acpiRSDPAddr {
		t.Fatalf("round-trip RSDP pointer = %#x, want %#x", decoded.AcpiRsdpAddr, acpiRSDPAddr)
	}
}

func sumBytes(data []byte) byte {
	var sum byte
	for _, value := range data {
		sum += value
	}
	return sum
}
