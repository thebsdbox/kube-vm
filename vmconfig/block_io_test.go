package vmconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/virtio"
)

func TestBuildIOUringBlockAndISO(t *testing.T) {
	dir := t.TempDir()
	kernel := filepath.Join(dir, "kernel")
	disk := filepath.Join(dir, "disk.img")
	iso := filepath.Join(dir, "installer.iso")
	for _, path := range []string{kernel, disk, iso} {
		if err := os.WriteFile(path, make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		enabled          bool
		depth, wantDepth int
	}{
		{false, 0, 32}, {true, 0, 32}, {true, 1, 1}, {true, 256, 256},
	} {
		t.Run(fmt.Sprintf("%v/%d", tt.enabled, tt.depth), func(t *testing.T) {
			cfg, _, err := Build(Options{KernelPath: kernel, BlockSpecs: []string{disk}, ISOPath: iso, IOUring: tt.enabled, IOUringQueueDepth: tt.depth})
			if err != nil {
				t.Fatal(err)
			}
			defer closeRestoredConfig(t, cfg)
			if len(cfg.Devices) != 2 {
				t.Fatalf("devices = %d", len(cfg.Devices))
			}
			for i, device := range cfg.Devices {
				block := device.(*virtio.BlockDevice)
				if block.IOUring != tt.enabled || block.IOUringQueueDepth != tt.wantDepth || block.ReadOnly != (i == 1) {
					t.Fatalf("device %d options: enabled=%v depth=%d readOnly=%v", i, block.IOUring, block.IOUringQueueDepth, block.ReadOnly)
				}
			}
			data, err := json.Marshal(cfg.SnapshotConfig)
			if err != nil {
				t.Fatal(err)
			}
			var saved map[string]any
			if err := json.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			for key := range saved {
				if strings.Contains(strings.ToLower(key), "uring") {
					t.Fatalf("host acceleration leaked into snapshot config: %s", key)
				}
			}
		})
	}
}

func TestBuildRejectsIOUringDepthBeforeReadingAssets(t *testing.T) {
	for _, depth := range []int{-1, 257} {
		for _, snapshot := range []string{"", "missing.snapshot"} {
			_, _, err := Build(Options{IOUring: true, IOUringQueueDepth: depth, SnapshotPath: snapshot})
			if err == nil || !strings.Contains(err.Error(), "queue depth") {
				t.Fatalf("depth %d snapshot %q: error = %v", depth, snapshot, err)
			}
		}
		if err := ValidateIOUringOptions(false, depth); err != nil {
			t.Fatalf("disabled depth %d: %v", depth, err)
		}
	}
}

func TestSnapshotIOUringHostOptions(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			path, state := snapshotFixture(t)
			addSnapshotAsset(t, path, state, make([]byte, 4096), false, false)
			addSnapshotAsset(t, path, state, make([]byte, 4096), true, true)
			var observed int
			cfg, _, err := Build(Options{
				SnapshotPath: path, Snapshot: state, IOUring: enabled, IOUringQueueDepth: 64,
				OnBlockDevice: func(block *virtio.BlockDevice) {
					observed++
					if block.IOUring != enabled || block.IOUringQueueDepth != 64 {
						t.Errorf("restore callback host options = (%v, %d)", block.IOUring, block.IOUringQueueDepth)
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(filepath.Dir(cfg.Devices[0].(*virtio.BlockDevice).Storage.(*virtio.FileStorage).File.Name()))
			defer closeRestoredConfig(t, cfg)
			if observed != 2 {
				t.Fatalf("restore callbacks = %d, want 2", observed)
			}
			for _, device := range cfg.Devices {
				block := device.(*virtio.BlockDevice)
				if block.IOUring != enabled || block.IOUringQueueDepth != 64 {
					t.Fatal("restore lost host options")
				}
			}
		})
	}
}
