package kubevm

import (
	"context"
	"strings"
	"testing"
)

func TestDefaultIOUringDisabled(t *testing.T) {
	opts := DefaultOptions()
	if opts.IOUring || opts.IOUringQueueDepth != 32 {
		t.Fatalf("default options = (%v, %d)", opts.IOUring, opts.IOUringQueueDepth)
	}
}

func TestRunRejectsIOUringDepthEarly(t *testing.T) {
	for _, server := range []bool{false, true} {
		err := Run(context.Background(), Options{ServerMode: server, IOUring: true, IOUringQueueDepth: 257})
		if err == nil || !strings.Contains(err.Error(), "queue depth") {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestStartRejectsIOUringDepthBeforeProvisioning(t *testing.T) {
	s := &vmServer{}
	for _, depth := range []int{-1, 257} {
		_, err := s.Start("test", map[string]any{"io_uring_block": true, "io_uring_queue_depth": depth, "snapshot": "missing.vm"})
		if err == nil || !strings.Contains(err.Error(), "queue depth") {
			t.Fatalf("depth %d: error = %v", depth, err)
		}
		if len(s.starting) != 0 || len(s.vms) != 0 {
			t.Fatal("invalid depth altered server state")
		}
	}
}
