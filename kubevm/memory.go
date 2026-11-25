package kubevm

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"kube-vm/virtio"
	"kube-vm/vmm"
)

type memoryCandidate struct {
	uid     string
	vm      *vmm.VM
	maximum uint64
	status  virtio.BalloonStatus
}

func localMemoryBalancer(vm *vmm.VM, cfg vmm.Config) *vmServer {
	if !cfg.MemoryBalancing {
		return nil
	}
	return &vmServer{vms: map[string]*vmController{"local": {uid: "local", vm: vm, memMiB: cfg.MemSize >> 20}}}
}

func (s *vmServer) balanceMemory(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.balanceMemoryTick(ctx, now)
		}
	}
}

func (s *vmServer) balanceMemoryTick(ctx context.Context, now time.Time) {
	s.mu.Lock()
	controllers := make([]*vmController, 0, len(s.vms))
	for _, c := range s.vms {
		if c != nil {
			controllers = append(controllers, c)
		}
	}
	s.mu.Unlock()
	var candidates []memoryCandidate
	for _, c := range controllers {
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		vm, stopped := c.vm, c.shuttingDown
		uid, maximum := c.uid, uint64(c.memMiB)<<20
		c.mu.Unlock()
		if vm == nil || stopped || vm.IsPaused() {
			continue
		}
		status := vm.MemoryBalloon()
		if freshBalloon(status, now) {
			candidates = append(candidates, memoryCandidate{uid: uid, vm: vm, maximum: maximum, status: status})
		}
	}
	if len(candidates) == 0 || ctx.Err() != nil {
		return
	}
	total, available, err := readMemoryHeadroom()
	if err != nil {
		slog.Warn("Memory balancing skipped: host memory unavailable", "error", err)
		return
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].uid < candidates[j].uid })
	for _, c := range candidates {
		if ctx.Err() != nil {
			return
		}
		if c.vm.IsPaused() {
			continue
		}
		target := memoryTarget(c.status, c.maximum, total, available)
		if target == c.status.TargetMemory {
			continue
		}
		if err := c.vm.SetMemoryTarget(target); err != nil {
			vmLogger(c.uid).Warn("Memory balancing target update failed", "target_bytes", target, "error", err)
			continue
		}
		vmLogger(c.uid).Debug("Memory balloon target updated", "previous_bytes", c.status.TargetMemory, "target_bytes", target, "host_available_bytes", available)
		if target > c.status.TargetMemory {
			available -= target - c.status.TargetMemory
		}
		// Do not count requested inflation as host capacity before it completes.
	}
}

func parseMemoryInfo(data string) (total, available uint64, err error) {
	foundAvailable := false
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || (fields[0] != "MemTotal:" && fields[0] != "MemAvailable:") {
			continue
		}
		if len(fields) != 3 || fields[2] != "kB" {
			return 0, 0, fmt.Errorf("invalid meminfo line %q", line)
		}
		value, parseErr := strconv.ParseUint(fields[1], 10, 64)
		if parseErr != nil || value > ^uint64(0)/1024 {
			return 0, 0, fmt.Errorf("invalid meminfo value %q", fields[1])
		}
		if fields[0] == "MemTotal:" {
			total = value * 1024
		} else {
			available, foundAvailable = value*1024, true
		}
	}
	if total == 0 || !foundAvailable || available > total {
		return 0, 0, fmt.Errorf("missing or inconsistent MemTotal/MemAvailable")
	}
	return total, available, nil
}

func readMemoryHeadroom() (uint64, uint64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	total, available, err := parseMemoryInfo(string(data))
	if err != nil {
		return 0, 0, err
	}
	// In a cgroup namespace the process's relative path may not exist on the
	// mounted hierarchy. Its mount root still supplies the container's limit.
	root := "/sys/fs/cgroup"
	directory := root
	if groups, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		for _, line := range strings.Split(string(groups), "\n") {
			if strings.HasPrefix(line, "0::") {
				path := filepath.Join(root, filepath.Clean("/"+strings.TrimPrefix(line, "0::")))
				if _, err := os.Stat(filepath.Join(path, "memory.max")); err == nil {
					directory = path
				}
				break
			}
		}
	}
	for {
		limitData, err := os.ReadFile(filepath.Join(directory, "memory.max"))
		if err == nil && strings.TrimSpace(string(limitData)) != "max" {
			limit, err := strconv.ParseUint(strings.TrimSpace(string(limitData)), 10, 64)
			if err != nil {
				return 0, 0, fmt.Errorf("cgroup memory.max: %w", err)
			}
			currentData, err := os.ReadFile(filepath.Join(directory, "memory.current"))
			if err != nil {
				return 0, 0, err
			}
			current, err := strconv.ParseUint(strings.TrimSpace(string(currentData)), 10, 64)
			if err != nil {
				return 0, 0, fmt.Errorf("cgroup memory.current: %w", err)
			}
			total, available = cgroupMemoryHeadroom(total, available, limit, current)
		} else if err != nil && !os.IsNotExist(err) {
			return 0, 0, err
		}
		if directory == root {
			break
		}
		directory = filepath.Dir(directory)
	}
	return total, available, nil
}
