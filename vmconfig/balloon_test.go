package vmconfig

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/virtio"
	"kube-vm/virtio/mmio"
	"kube-vm/vmm"
)

func TestMemoryBalancingValidationBeforeOpeningAssets(t *testing.T) {
	for _, opts := range []Options{
		{MemoryMinMiB: 256},
		{MemoryBalancing: true, MemoryMinMiB: -1},
		{MemoryBalancing: true, MemMiB: 128, MemoryMinMiB: 256},
		{MemoryBalancing: true, MemMiB: math.MaxInt, MemoryMinMiB: math.MaxInt},
	} {
		opts.KernelPath = "/missing/balloon-test-kernel"
		_, _, err := Build(opts)
		if err == nil || strings.Contains(err.Error(), "no such file") {
			t.Fatalf("invalid memory options did not fail before kernel read: %v", err)
		}
	}
}

func TestMemoryBalancingBuildDefaultAndOptIn(t *testing.T) {
	firmware := filepath.Join(t.TempDir(), "firmware")
	if err := os.WriteFile(firmware, []byte{0}, 0600); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		cfg, _, err := Build(Options{FirmwarePath: firmware, MemoryBalancing: enabled, MemMiB: 512})
		if err != nil {
			t.Fatal(err)
		}
		wantMin, wantDevices := 0, 0
		if enabled {
			wantMin, wantDevices = 256<<20, 1
		}
		if cfg.MemoryBalancing != enabled || cfg.MemoryMin != wantMin ||
			cfg.SnapshotConfig.MemoryBalancing != enabled || cfg.SnapshotConfig.MemoryMin != wantMin ||
			len(cfg.Devices) != wantDevices {
			t.Fatalf("unexpected balloon config: %+v", cfg)
		}
		if enabled {
			if _, ok := cfg.Devices[0].(*virtio.BalloonDevice); !ok {
				t.Fatal("balloon device was not attached")
			}
		}
	}
}

func TestMemoryBalancingOptionBounds(t *testing.T) {
	for _, tc := range []struct {
		enabled  bool
		min, max int
	}{
		{false, 0, 512}, {true, 0, 512}, {true, 256, 512}, {true, 512, 512}, {true, 1024, 0},
	} {
		if err := ValidateMemoryBalancingOptions(tc.enabled, tc.min, tc.max); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryBalancingSnapshotOptionsAndDeviceOrder(t *testing.T) {
	state := &vmm.VMSnapshot{
		Config:      vmm.SnapshotConfig{MemSize: 512 << 20, MemoryBalancing: true, MemoryMin: 128 << 20},
		DeviceState: []mmio.DeviceState{{Type: virtio.BalloonDeviceID}},
	}
	opts, err := snapshotOptions(Options{}, state)
	if err != nil {
		t.Fatal(err)
	}
	if !opts.MemoryBalancing || opts.MemoryMinMiB != 128 {
		t.Fatalf("restore lost balloon options: %+v", opts)
	}
	devices, err := snapshotDeviceOrder([]virtio.DeviceConfig{&virtio.BalloonDevice{}}, state)
	if err != nil || len(devices) != 1 {
		t.Fatalf("restore balloon device: %v", err)
	}
}
