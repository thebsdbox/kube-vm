//go:build linux

package hoststats

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var globalCPUMu sync.Mutex

var globalCPUPrev struct {
	idle  uint64
	total uint64
	ok    bool
}

func ReadTaskCPUSec(tid int) (float64, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/schedstat", tid))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(b))
	if len(fields) < 1 {
		return 0, fmt.Errorf("schedstat parse failed for tid %d", tid)
	}
	ns, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, err
	}
	return float64(ns) / float64(time.Second), nil
}

func ReadGlobalCPUPct() (float64, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, err
	}
	idle, total, err := parseProcStatCPULine(string(b))
	if err != nil {
		return 0, err
	}

	globalCPUMu.Lock()
	defer globalCPUMu.Unlock()
	if !globalCPUPrev.ok {
		globalCPUPrev.idle = idle
		globalCPUPrev.total = total
		globalCPUPrev.ok = true
		return 0, nil
	}
	prevIdle := globalCPUPrev.idle
	prevTotal := globalCPUPrev.total
	if idle < prevIdle || total < prevTotal {
		globalCPUPrev.idle = idle
		globalCPUPrev.total = total
		return 0, nil
	}
	idleDelta := idle - prevIdle
	totalDelta := total - prevTotal
	globalCPUPrev.idle = idle
	globalCPUPrev.total = total
	if totalDelta == 0 {
		return 0, nil
	}
	busyDelta := totalDelta - idleDelta
	return ClampPercent(float64(busyDelta) * 100 / float64(totalDelta)), nil
}

func ReadProcessRSSBytes() (uint64, error) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		return ParseStatusLineUint64(line, "VmRSS:", "kB", 1024)
	}
	return 0, fmt.Errorf("VmRSS not found in /proc/self/status")
}

func parseProcStatCPULine(contents string) (uint64, uint64, error) {
	for _, line := range strings.Split(contents, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		values := make([]uint64, 0, len(fields)-1)
		for _, field := range fields[1:] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return 0, 0, err
			}
			values = append(values, value)
		}
		var total uint64
		for _, value := range values {
			total += value
		}
		idle := values[3]
		if len(values) > 4 {
			idle += values[4]
		}
		return idle, total, nil
	}
	return 0, 0, fmt.Errorf("cpu line not found in /proc/stat")
}
