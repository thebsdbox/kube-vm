package vmm

import (
	"sync"
	"time"
)

// MC146818-compatible CMOS real-time clock. Guests without a paravirtual
// wall clock read the date and time from here during boot, so the clock
// tracks host UTC time plus any offset the guest programs (e.g. hwclock -w).
const (
	rtcIndexPort = 0x70
	rtcDataPort  = 0x71

	rtcSeconds  = 0x00
	rtcMinutes  = 0x02
	rtcHours    = 0x04
	rtcWeekday  = 0x06
	rtcMonthDay = 0x07
	rtcMonth    = 0x08
	rtcYear     = 0x09
	rtcRegA     = 0x0a
	rtcRegB     = 0x0b
	rtcRegC     = 0x0c
	rtcRegD     = 0x0d
	rtcCentury  = 0x32

	rtcRegAUIP    = 0x80
	rtcRegBSet    = 0x80
	rtcRegBBinary = 0x04
	rtcRegB24Hour = 0x02
	rtcRegDVRT    = 0x80
	rtcHourPM     = 0x80
)

type rtcDevice struct {
	mu     sync.Mutex
	now    func() time.Time
	offset time.Duration
	index  byte
	ram    [128]byte
}

func newRTCDevice(now func() time.Time) *rtcDevice {
	if now == nil {
		now = time.Now
	}
	d := &rtcDevice{now: now}
	d.ram[rtcRegA] = 0x26 // 32.768kHz time base, 1024Hz periodic rate
	d.ram[rtcRegB] = rtcRegB24Hour
	d.ram[rtcRegD] = rtcRegDVRT
	return d
}

func (d *rtcDevice) handles(port uint16) bool {
	return port == rtcIndexPort || port == rtcDataPort
}

func (d *rtcDevice) read(port uint16, data []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range data {
		if port == rtcIndexPort {
			data[i] = d.index
			continue
		}
		data[i] = d.readRegister(d.index)
	}
}

func (d *rtcDevice) write(port uint16, data []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, value := range data {
		if port == rtcIndexPort {
			// Bit 7 is the NMI mask; it does not select a register.
			d.index = value & 0x7f
			continue
		}
		d.writeRegister(d.index, value)
	}
}

func isRTCTimeRegister(reg byte) bool {
	switch reg {
	case rtcSeconds, rtcMinutes, rtcHours, rtcWeekday, rtcMonthDay, rtcMonth, rtcYear, rtcCentury:
		return true
	}
	return false
}

func (d *rtcDevice) readRegister(reg byte) byte {
	switch {
	case reg == rtcRegA:
		return d.ram[rtcRegA] &^ rtcRegAUIP
	case reg == rtcRegC:
		return 0
	case reg == rtcRegD:
		return rtcRegDVRT
	case isRTCTimeRegister(reg) && d.ram[rtcRegB]&rtcRegBSet == 0:
		d.latch()
	}
	return d.ram[reg]
}

func (d *rtcDevice) writeRegister(reg byte, value byte) {
	switch {
	case reg == rtcRegA:
		d.ram[rtcRegA] = value &^ rtcRegAUIP
	case reg == rtcRegB:
		old := d.ram[rtcRegB]
		if old&rtcRegBSet == 0 && value&rtcRegBSet != 0 {
			// Freeze the current time so the guest can update it field by field.
			d.latch()
		}
		d.ram[rtcRegB] = value
		if old&rtcRegBSet != 0 && value&rtcRegBSet == 0 {
			d.commit()
		}
	case reg == rtcRegC, reg == rtcRegD:
		// Read-only status registers.
	case isRTCTimeRegister(reg):
		if d.ram[rtcRegB]&rtcRegBSet != 0 {
			d.ram[reg] = value
			return
		}
		d.latch()
		d.ram[reg] = value
		d.commit()
	default:
		d.ram[reg] = value
	}
}

func (d *rtcDevice) clock() time.Time {
	return d.now().UTC().Add(d.offset)
}

// latch copies the current clock into the time registers.
func (d *rtcDevice) latch() {
	t := d.clock()
	d.ram[rtcSeconds] = d.encode(t.Second())
	d.ram[rtcMinutes] = d.encode(t.Minute())
	d.ram[rtcHours] = d.encodeHour(t.Hour())
	d.ram[rtcWeekday] = d.encode(int(t.Weekday()) + 1)
	d.ram[rtcMonthDay] = d.encode(t.Day())
	d.ram[rtcMonth] = d.encode(int(t.Month()))
	d.ram[rtcYear] = d.encode(t.Year() % 100)
	d.ram[rtcCentury] = d.encode(t.Year() / 100)
}

// commit sets the clock offset from the time registers.
func (d *rtcDevice) commit() {
	year := d.decode(d.ram[rtcCentury])*100 + d.decode(d.ram[rtcYear])
	t := time.Date(year, time.Month(d.decode(d.ram[rtcMonth])), d.decode(d.ram[rtcMonthDay]),
		d.decodeHour(d.ram[rtcHours]), d.decode(d.ram[rtcMinutes]), d.decode(d.ram[rtcSeconds]), 0, time.UTC)
	d.offset = t.Sub(d.now().UTC().Truncate(time.Second))
}

func (d *rtcDevice) encode(v int) byte {
	if d.ram[rtcRegB]&rtcRegBBinary != 0 {
		return byte(v)
	}
	return byte((v/10)<<4 | v%10)
}

func (d *rtcDevice) decode(v byte) int {
	if d.ram[rtcRegB]&rtcRegBBinary != 0 {
		return int(v)
	}
	return int(v>>4)*10 + int(v&0x0f)
}

func (d *rtcDevice) encodeHour(h int) byte {
	if d.ram[rtcRegB]&rtcRegB24Hour != 0 {
		return d.encode(h)
	}
	h12 := h % 12
	if h12 == 0 {
		h12 = 12
	}
	v := d.encode(h12)
	if h >= 12 {
		v |= rtcHourPM
	}
	return v
}

func (d *rtcDevice) decodeHour(v byte) int {
	if d.ram[rtcRegB]&rtcRegB24Hour != 0 {
		return d.decode(v)
	}
	h := d.decode(v&^rtcHourPM) % 12
	if v&rtcHourPM != 0 {
		h += 12
	}
	return h
}
