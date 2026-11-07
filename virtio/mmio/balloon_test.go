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
	balloonMMIOWrite(t, b, regStatus, operatingNormally)
	if !balloon.Status().Ready {
		t.Fatal("Linux balloon negotiation without indirect descriptors failed")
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
