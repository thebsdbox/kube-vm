package kubevm

import (
	"context"
	"strings"
	"testing"
)

func TestMemoryBalancingDefaultsAndEarlyValidation(t *testing.T) {
	opts := DefaultOptions()
	if opts.MemoryBalancing || opts.MemoryMinMiB != 0 {
		t.Fatal("memory balancing must be opt in")
	}
	for _, payload := range []map[string]any{
		{"memory_min": 64},
		{"memory_balancing": true, "memory_min": 0},
		{"memory_balancing": true, "mem": 128, "memory_min": 129},
	} {
		s := &vmServer{}
		payload["base_disk"] = "does-not-exist"
		_, err := s.Start("test", payload)
		if err == nil || !strings.Contains(err.Error(), "memory_min") {
			t.Fatalf("expected memory validation before asset access: %v", err)
		}
		if len(s.starting) != 0 || len(s.vms) != 0 {
			t.Fatal("invalid memory options changed daemon state")
		}
	}
	for _, server := range []bool{false, true} {
		opts.ServerMode, opts.MemoryMinMiB = server, 64
		if err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "memory_min") {
			t.Fatalf("Run early validation: %v", err)
		}
	}
}

func TestParseHostMemoryInfo(t *testing.T) {
	total, available, err := parseMemoryInfo("MemTotal: 2048 kB\nMemFree: 8 kB\nMemAvailable: 1024 kB\n")
	if err != nil || total != 2*memoryMiB || available != memoryMiB {
		t.Fatalf("got %d %d %v", total, available, err)
	}
	for _, data := range []string{"", "MemTotal: 2048 kB", "MemTotal: 2048 kB\nMemAvailable: 4096 kB", "MemTotal: bad kB\nMemAvailable: 0 kB"} {
		if _, _, err := parseMemoryInfo(data); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
}
