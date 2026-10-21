//go:build linux && amd64

package linux

import (
	"encoding/binary"
	"fmt"
)

const (
	acpiRSDPAddr = 0x000e0000
	acpiRSDTAddr = 0x000e0100
	acpiFADTAddr = 0x000e0200
	acpiMADTAddr = 0x000e0300
	acpiDSDTAddr = 0x000e1000

	acpiPM1EventPort   = 0x0400
	acpiPM1ControlPort = 0x0404
	acpiSCIIRQ         = 9
)

func installACPITables(mem []byte, numCPU int) error {
	if numCPU < 1 || numCPU > 255 {
		return fmt.Errorf("invalid CPU count for ACPI MADT: %d", numCPU)
	}
	rsdp := buildRSDP(acpiRSDTAddr)
	rsdtBody := make([]byte, 8)
	binary.LittleEndian.PutUint32(rsdtBody, acpiFADTAddr)
	binary.LittleEndian.PutUint32(rsdtBody[4:], acpiMADTAddr)
	rsdt := buildACPITable("RSDT", rsdtBody)
	fadt := buildFADT(acpiDSDTAddr)
	madt := buildMADT(numCPU)
	dsdt := buildDSDT()
	tables := []struct {
		addr  int
		bytes []byte
	}{
		{acpiRSDPAddr, rsdp},
		{acpiRSDTAddr, rsdt},
		{acpiFADTAddr, fadt},
		{acpiMADTAddr, madt},
		{acpiDSDTAddr, dsdt},
	}
	for _, table := range tables {
		if table.addr < 0 || len(table.bytes) > len(mem)-table.addr {
			return fmt.Errorf("guest memory too small for ACPI table at %#x", table.addr)
		}
		copy(mem[table.addr:], table.bytes)
	}
	return nil
}

func buildMADT(numCPU int) []byte {
	const (
		madtHeaderLen = 8
		lapicLen      = 8
		ioapicLen     = 12
		overrideLen   = 10
	)
	body := make([]byte, madtHeaderLen+numCPU*lapicLen+ioapicLen+overrideLen)
	binary.LittleEndian.PutUint32(body[0:4], defaultLAPICAddr)
	binary.LittleEndian.PutUint32(body[4:8], 1) // PCAT_COMPAT
	offset := madtHeaderLen
	for cpu := 0; cpu < numCPU; cpu++ {
		body[offset] = 0 // Processor Local APIC
		body[offset+1] = lapicLen
		body[offset+2] = byte(cpu)
		body[offset+3] = byte(cpu)
		binary.LittleEndian.PutUint32(body[offset+4:offset+8], 1)
		offset += lapicLen
	}
	body[offset] = 1 // I/O APIC
	body[offset+1] = ioapicLen
	body[offset+2] = 0
	binary.LittleEndian.PutUint32(body[offset+4:offset+8], defaultIOAPICAddr)
	binary.LittleEndian.PutUint32(body[offset+8:offset+12], 0)
	offset += ioapicLen
	body[offset] = 2 // Interrupt Source Override
	body[offset+1] = overrideLen
	body[offset+2] = 0                                        // ISA bus
	body[offset+3] = 0                                        // IRQ0
	binary.LittleEndian.PutUint32(body[offset+4:offset+8], 2) // GSI2
	return buildACPITable("APIC", body)
}

func buildRSDP(rsdtAddr uint32) []byte {
	b := make([]byte, 20)
	copy(b[:8], "RSD PTR ")
	copy(b[9:15], "KUBEVM")
	b[15] = 0
	binary.LittleEndian.PutUint32(b[16:20], rsdtAddr)
	b[8] = checksum8(b)
	return b
}

func buildACPITable(signature string, body []byte) []byte {
	b := make([]byte, 36+len(body))
	copy(b[:4], signature)
	binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)))
	b[8] = 1
	copy(b[10:16], "KUBEVM")
	copy(b[16:24], "KUBEVM  ")
	binary.LittleEndian.PutUint32(b[24:28], 1)
	copy(b[28:32], "KVM ")
	binary.LittleEndian.PutUint32(b[32:36], 1)
	copy(b[36:], body)
	b[9] = checksum8(b)
	return b
}

func buildFADT(dsdtAddr uint32) []byte {
	const fadtLength = 116
	b := buildACPITable("FACP", make([]byte, fadtLength-36))
	binary.LittleEndian.PutUint32(b[40:44], dsdtAddr)
	binary.LittleEndian.PutUint16(b[46:48], acpiSCIIRQ)
	binary.LittleEndian.PutUint32(b[56:60], acpiPM1EventPort)
	binary.LittleEndian.PutUint32(b[64:68], acpiPM1ControlPort)
	b[88] = 4                                           // PM1 event block contains 16-bit status and enable registers.
	b[89] = 2                                           // PM1 control register width.
	binary.LittleEndian.PutUint32(b[112:116], 1|(1<<4)) // WBINVD and control-method power button.
	b[9] = 0
	b[9] = checksum8(b)
	return b
}

func buildDSDT() []byte {
	// Name (_S5, Package (2) { 5, 5 }); Scope (\_SB) { Device (PWRB) { Name (_HID, EisaId ("PNP0C0C")) } }
	aml := []byte{
		0x08, 0x5f, 0x53, 0x35, 0x5f, 0x12, 0x06, 0x02, 0x0a, 0x05, 0x0a, 0x05,
		0x10, 0x15, 0x5f, 0x53, 0x42, 0x5f,
		0x5b, 0x82, 0x0f, 0x50, 0x57, 0x52, 0x42,
		0x08, 0x5f, 0x48, 0x49, 0x44, 0x0c, 0x0c, 0x0c, 0xd0, 0x41,
	}
	return buildACPITable("DSDT", aml)
}
