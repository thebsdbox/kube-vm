package mmio

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"
	"unsafe"

	"kube-vm/virtio"
	"kube-vm/virtio/virtq"
)

func balloonTestBus(t *testing.T) (*Bus, *virtio.BalloonDevice, []byte) {
	t.Helper()
	mem := make([]byte, 16*virtio.BalloonPageSize)
	at := func(addr uint64, size int) ([]byte, error) {
		if size < 0 || addr > uint64(len(mem)) || uint64(size) > uint64(len(mem))-addr {
			return nil, errors.New("outside RAM")
		}
		return mem[int(addr) : int(addr)+size], nil
	}
	balloon := &virtio.BalloonDevice{
		MemorySize: uint64(len(mem)), Minimum: uint64(len(mem)) / 2, MemAt: at,
		Discard: func(addr uint64, size int) error {
			pages, err := at(addr, size)
			if err != nil {
				return err
			}
			clear(pages)
			return nil
		},
	}
	b, err := NewBus([]virtio.DeviceConfig{balloon}, Config{MemAt: at})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	return b, balloon, mem
}

func balloonMMIOWrite(t *testing.T, b *Bus, off int, value uint32) {
	t.Helper()
	data := make([]byte, 4)
	binary.LittleEndian.PutUint32(data, value)
	if _, err := b.HandleMMIO(b.dev[0].info.Addr+uint64(off), data, true); err != nil {
		t.Fatalf("write %#x: %v", off, err)
	}
}

func TestBalloonMMIONegotiationConfigurationAndInflate(t *testing.T) {
	b, balloon, mem := balloonTestBus(t)
	required := uint64(virtio.RequiredFeatures &^ virtio.FIndirectDesc)
	features := required | b.dev[0].handler.GetFeatures()
	balloonMMIOWrite(t, b, regStatus, negotiatingFeatures)
	balloonMMIOWrite(t, b, regDriverFeaturesSel, 0)
	// Linux first negotiates transport features, then clears indirect in validate.
	balloonMMIOWrite(t, b, regDriverFeatures, uint32(features|virtio.FIndirectDesc))
	balloonMMIOWrite(t, b, regDriverFeatures, uint32(features))
	if b.dev[0].state.driverFeatures&virtio.FIndirectDesc != 0 {
		t.Fatal("feature renegotiation did not clear indirect descriptors")
	}
	balloonMMIOWrite(t, b, regDriverFeaturesSel, 1)
	balloonMMIOWrite(t, b, regDriverFeatures, uint32(features>>32))
	balloonMMIOWrite(t, b, regStatus, configuringQueues)
	balloonMMIOWrite(t, b, regQueueSel, 0)
	balloonMMIOWrite(t, b, regQueueNum, 4)
	balloonMMIOWrite(t, b, regQueueDescLow, 0x1000)
	balloonMMIOWrite(t, b, regQueueDriverLow, 0x2000)
	balloonMMIOWrite(t, b, regQueueDeviceLow, 0x2004)
	balloonMMIOWrite(t, b, regQueueReady, 1)
	balloonMMIOWrite(t, b, regQueueSel, 2)
	balloonMMIOWrite(t, b, regQueueNum, 4)
	balloonMMIOWrite(t, b, regQueueDescLow, 0x5000)
	balloonMMIOWrite(t, b, regQueueDriverLow, 0x6000)
	balloonMMIOWrite(t, b, regQueueDeviceLow, 0x6004)
	balloonMMIOWrite(t, b, regQueueReady, 1)
	// Linux init_vqs primes and kicks stats before probe sets DRIVER_OK.
	binary.LittleEndian.PutUint16(mem[0x7000:], 6)
	binary.LittleEndian.PutUint64(mem[0x7002:], balloon.Minimum)
	*(*virtq.Desc)(unsafe.Pointer(&mem[0x5000])) = virtq.Desc{Addr: 0x7000, Len: 10, Flags: virtq.DescFAvail}
	balloonMMIOWrite(t, b, regQueueNotify, 2)
	if balloon.Status().Ready {
		t.Fatal("priming stats marked the driver ready before DRIVER_OK")
	}
	balloonMMIOWrite(t, b, regStatus, operatingNormally)
	if !balloon.Status().Ready {
		t.Fatal("Linux balloon negotiation without indirect descriptors failed")
	}
	statsDeadline := time.Now().Add(6 * time.Second)
	for balloon.Status().StatsUpdatedAt.IsZero() {
		if time.Now().After(statsDeadline) {
			t.Fatal("primed statistics were not polled after DRIVER_OK")
		}
		time.Sleep(time.Millisecond)
	}
	if balloon.Status().AvailableMemory != balloon.Minimum {
		t.Fatal("primed statistics reported incorrect available memory")
	}
	if err := balloon.SetTarget(balloon.Minimum); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4)
	if _, err := b.HandleMMIO(b.dev[0].info.Addr+regInterruptStatus, data, false); err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(data)&intStatusConfigChange == 0 {
		t.Fatal("target update did not raise config interrupt")
	}
	if _, err := b.HandleMMIO(b.dev[0].info.Addr+regDeviceConfigStart, data, false); err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(data) != 8 {
		t.Fatal("guest sees incorrect num_pages")
	}
	for i := 0x4000; i < 0x5000; i++ {
		mem[i] = 0xab
	}
	binary.LittleEndian.PutUint32(mem[0x3000:], 4)
	*(*virtq.Desc)(unsafe.Pointer(&mem[0x1000])) = virtq.Desc{Addr: 0x3000, Len: 4, Flags: virtq.DescFAvail}
	balloonMMIOWrite(t, b, regQueueNotify, 0)
	deadline := time.Now().Add(time.Second)
	for {
		release := b.Quiesce()
		completed := mem[0x4000] == 0
		release()
		if completed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inflate queue was not processed")
		}
		time.Sleep(time.Millisecond)
	}
	balloonMMIOWrite(t, b, regDeviceConfigStart+4, 1)
	if balloon.Status().ActualMemory != balloon.MemorySize-virtio.BalloonPageSize {
		t.Fatal("guest actual config write was not applied")
	}
	release := b.Quiesce()
	states := b.ExportDeviceState()
	copyRAM := append([]byte(nil), mem...)
	release()
	restored, restoredBalloon, restoredRAM := balloonTestBus(t)
	copy(restoredRAM, copyRAM)
	release = restored.Quiesce()
	err := restored.RestoreDeviceState(states)
	release()
	if err != nil {
		t.Fatal(err)
	}
	if s := restoredBalloon.Status(); !s.Ready || s.TargetMemory != balloon.Minimum || s.ActualMemory != balloon.Status().ActualMemory {
		t.Fatalf("restored balloon status: %+v", s)
	}
	balloonMMIOWrite(t, b, regStatus, 0)
	if balloon.Status().Ready {
		t.Fatal("device reset left balloon ready")
	}
}

func TestBalloonRequiredFeatureExceptionIsDeviceSpecific(t *testing.T) {
	b, _, _ := balloonTestBus(t)
	if b.dev[0].requiredFeatures()&virtio.FIndirectDesc != 0 {
		t.Fatal("balloon requires indirect descriptors")
	}
	console := &device{handler: new(snapshotHandler)}
	if console.requiredFeatures() != virtio.RequiredFeatures {
		t.Fatal("existing devices lost required features")
	}
}

func TestEarlyQueueNotifyOnlyAllowsConfiguredBalloonStats(t *testing.T) {
	for _, tc := range []struct {
		name   string
		typ    virtio.DeviceID
		status uint32
		queue  uint32
		ready  uint32
	}{
		{"inflate", virtio.BalloonDeviceID, configuringQueues, 0, 1},
		{"deflate", virtio.BalloonDeviceID, configuringQueues, 1, 1},
		{"unconfigured stats", virtio.BalloonDeviceID, configuringQueues, 2, 0},
		{"before features", virtio.BalloonDeviceID, negotiatingFeatures, 2, 1},
		{"failed", virtio.BalloonDeviceID, configuringQueues | statusFailed, 2, 1},
		{"needs reset", virtio.BalloonDeviceID, configuringQueues | statusNeedsReset, 2, 1},
		{"other device", virtio.SocketDeviceID, configuringQueues, 2, 1},
		{"invalid queue", virtio.BalloonDeviceID, configuringQueues, 16, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &device{info: DeviceInfo{Type: tc.typ}, state: deviceState{status: tc.status}}
			if tc.queue < uint32(len(d.state.queue)) {
				d.state.queue[tc.queue].Ready = tc.ready
			}
			if err := d.writeQueueNotify(tc.queue); err == nil {
				t.Fatal("invalid early queue notification was accepted")
			}
		})
	}
}
