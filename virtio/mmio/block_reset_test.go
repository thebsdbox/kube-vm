package mmio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"kube-vm/virtio"
	"kube-vm/virtio/virtq"
)

func TestBlockMMIOResetAndRequeue(t *testing.T) {
	for _, useRing := range []bool{false, true} {
		t.Run(fmt.Sprintf("io_uring=%v", useRing), func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "block-reset-*")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := file.Truncate(4096); err != nil {
				t.Fatal(err)
			}
			mem := make([]byte, 4096)
			interrupt := make(chan struct{}, 1)
			metrics := virtio.NewBlockMetrics("file", 4096, false)
			b, err := NewBus([]virtio.DeviceConfig{virtio.BlockDevice{
				Storage: &virtio.FileStorage{File: file}, IOUring: useRing, IOUringQueueDepth: 2, Metrics: metrics,
			}}, Config{
				MemAt: func(addr uint64, size int) ([]byte, error) {
					if addr > uint64(len(mem)) || size < 0 || uint64(size) > uint64(len(mem))-addr {
						return nil, errors.New("outside guest memory")
					}
					return mem[int(addr) : int(addr)+size], nil
				},
				Notify: func(int) error { interrupt <- struct{}{}; return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			d := b.dev[0]
			write := func(register int, value uint32) {
				t.Helper()
				p := make([]byte, 4)
				binary.LittleEndian.PutUint32(p, value)
				if err := d.HandleMMIO(register, p, true); err != nil {
					t.Fatalf("write %#x=%#x: %v", register, value, err)
				}
			}
			for iteration := 0; iteration < 3; iteration++ {
				clear(mem)
				binary.LittleEndian.PutUint32(mem[0x400:], 1) // VIRTIO_BLK_T_OUT
				binary.LittleEndian.PutUint64(mem[0x408:], uint64(iteration))
				payload := fmt.Sprintf("req%d", iteration)
				copy(mem[0x420:], payload)
				mem[0x430] = 0xff
				for i, desc := range []struct {
					address uint64
					length  uint32
					flags   uint16
				}{
					{0x400, 16, virtq.DescFAvail | virtq.DescFNext},
					{0x420, 4, virtq.DescFAvail | virtq.DescFNext},
					{0x430, 1, virtq.DescFAvail | virtq.DescFWrite},
				} {
					p := mem[0x100+i*16:]
					binary.LittleEndian.PutUint64(p, desc.address)
					binary.LittleEndian.PutUint32(p[8:], desc.length)
					binary.LittleEndian.PutUint16(p[12:], 9)
					binary.LittleEndian.PutUint16(p[14:], desc.flags)
				}
				write(regStatus, negotiatingFeatures)
				write(regDriverFeaturesSel, 0)
				write(regDriverFeatures, uint32(virtio.RequiredFeatures&0xffffffff))
				write(regDriverFeaturesSel, 1)
				write(regDriverFeatures, uint32(virtio.RequiredFeatures>>32))
				write(regStatus, configuringQueues)
				write(regQueueSel, 0)
				write(regQueueNum, 4)
				write(regQueueDescLow, 0x100)
				write(regQueueDriverLow, 0x200)
				write(regQueueDeviceLow, 0x204)
				write(regQueueReady, 1)
				write(regStatus, operatingNormally)
				write(regQueueNotify, 0)
				select {
				case <-interrupt:
				case <-time.After(time.Second):
					t.Fatal("reinitialized block queue did not complete")
				}
				write(regStatus, 0)
				if mem[0x430] != 0 || len(d.queues) != 0 || len(d.qC) != 0 {
					t.Fatal("reset lost completion or retained old queues")
				}
				p := make([]byte, 4)
				if _, err := file.ReadAt(p, int64(iteration*512)); err != nil || string(p) != payload {
					t.Fatalf("iteration %d: data=%q error=%v", iteration, p, err)
				}
			}
			if stats := metrics.Snapshot(); stats.CompletedOps != 3 || stats.WriteBytes != 12 ||
				stats.Errors != 0 || stats.InFlight != 0 {
				t.Fatalf("reset/requeue metrics: %+v", stats)
			}
		})
	}
}
