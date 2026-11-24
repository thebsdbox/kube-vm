package mmio

import (
	"testing"

	"kube-vm/virtio"
)

func TestDeviceIRQsReserveRTCUnlessRestoringLegacyLayout(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "new VM"
		want := []int{5, 6, 7, 9, 10, 11}
		if legacy {
			name = "legacy checkpoint"
			want = []int{5, 6, 7, 8, 9, 10}
		}
		t.Run(name, func(t *testing.T) {
			devices := make([]virtio.DeviceConfig, len(want))
			for i := range devices {
				devices[i] = virtio.ConsoleDevice{}
			}
			var notified int
			b, err := NewBus(devices, Config{
				LegacyIRQs: legacy,
				Notify: func(irq int) error {
					notified = irq
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := b.Close(); err != nil {
					t.Error(err)
				}
			})
			seen := make(map[int]bool)
			for i, info := range b.Devices() {
				if info.IRQ != want[i] || seen[info.IRQ] {
					t.Fatalf("device %d IRQ=%d want %d (duplicate=%v)", i, info.IRQ, want[i], seen[info.IRQ])
				}
				seen[info.IRQ] = true
				var data [4]byte
				found, err := b.HandleMMIO(info.Addr+regDeviceID, data[:], false)
				if !found || err != nil || virtio.DeviceID(le.Uint32(data[:])) != info.Type {
					t.Fatalf("device %d MMIO: found=%v err=%v id=%d", i, found, err, le.Uint32(data[:]))
				}
				b.dev[i].state.status = operatingNormally
				if err := b.dev[i].notifyConfigChange(); err != nil {
					t.Fatal(err)
				}
				if notified != want[i] {
					t.Fatalf("device %d notified IRQ=%d want %d", i, notified, want[i])
				}
			}
		})
	}
}
