package hoststats

import (
	"fmt"
	"runtime"
	"time"
)

// DaemonSnapshot captures process-level runtime metrics for the kube-vm daemon.
type DaemonSnapshot struct {
	State          string
	StartedAt      string
	UptimeSec      int64
	VMTotal        int
	HostCPUPct     float64
	RSSBytes       uint64
	GoRoutines     int
	HeapAllocBytes uint64
	HeapObjects    uint64
}

func CaptureDaemonSnapshot(state string, startedAt time.Time, vmTotal int) DaemonSnapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	hostCPUPct, err := ReadGlobalCPUPct()
	if err != nil {
		hostCPUPct = 0
	}
	rssBytes, err := ReadProcessRSSBytes()
	if err != nil {
		rssBytes = 0
	}
	return DaemonSnapshot{
		State:          state,
		StartedAt:      startedAt.Format(time.RFC3339),
		UptimeSec:      int64(time.Since(startedAt).Seconds()),
		VMTotal:        vmTotal,
		HostCPUPct:     hostCPUPct,
		RSSBytes:       rssBytes,
		GoRoutines:     runtime.NumGoroutine(),
		HeapAllocBytes: ms.HeapAlloc,
		HeapObjects:    ms.HeapObjects,
	}
}

func ClampPercent(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

func ParseStatusLineUint64(line, prefix, unit string, scale uint64) (uint64, error) {
	if len(line) == 0 || prefix == "" || scale == 0 {
		return 0, fmt.Errorf("invalid status line parse arguments")
	}
	if len(line) < len(prefix) || line[:len(prefix)] != prefix {
		return 0, fmt.Errorf("status line %q missing prefix %q", line, prefix)
	}
	value := line[len(prefix):]
	if unit != "" {
		if len(value) < len(unit) || value[len(value)-len(unit):] != unit {
			return 0, fmt.Errorf("status line %q missing unit %q", line, unit)
		}
		value = value[:len(value)-len(unit)]
	}
	var parsed uint64
	_, err := fmt.Sscanf(value, "%d", &parsed)
	if err != nil {
		return 0, err
	}
	return parsed * scale, nil
}
