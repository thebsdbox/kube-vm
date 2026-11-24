package mmio

import (
	"strings"
	"testing"

	"kube-vm/virtio"
)

func TestGuestDriverFailureReturnsErrorAndAllowsReset(t *testing.T) {
	b, h, _ := snapshotTestBus(t)
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	d := b.dev[0]
	d.state.status = configuringQueues
	d.state.driverFeatures = virtio.RequiredFeatures

	var data [4]byte
	failed := uint32(configuringQueues | statusFailed)
	le.PutUint32(data[:], failed)
	found, err := b.HandleMMIO(d.info.Addr+regStatus, data[:], true)
	if !found || err == nil {
		t.Fatalf("guest failure: found=%v err=%v", found, err)
	}
	for _, detail := range []string{"console", "0xd0000000", "guest driver failed", "status=0x8b", "negotiated=", "offered=", "required="} {
		if !strings.Contains(err.Error(), detail) {
			t.Errorf("error %q missing %q", err, detail)
		}
	}
	if h.ready != 0 {
		t.Fatal("failed driver started handler")
	}
	if _, err := b.HandleMMIO(d.info.Addr+regStatus, data[:], false); err != nil {
		t.Fatal(err)
	}
	if got := le.Uint32(data[:]); got != failed {
		t.Fatalf("status: got %#x want %#x", got, failed)
	}

	le.PutUint32(data[:], 0)
	if _, err := b.HandleMMIO(d.info.Addr+regStatus, data[:], true); err != nil {
		t.Fatalf("reset failed device: %v", err)
	}
	if d.state.status != 0 {
		t.Fatalf("reset status = %#x", d.state.status)
	}

	balloonMMIOWrite(t, b, regStatus, negotiatingFeatures)
	balloonMMIOWrite(t, b, regDriverFeatures, uint32(virtio.RequiredFeatures&0xffffffff))
	balloonMMIOWrite(t, b, regDriverFeaturesSel, 1)
	balloonMMIOWrite(t, b, regDriverFeatures, uint32(virtio.RequiredFeatures>>32))
	balloonMMIOWrite(t, b, regStatus, configuringQueues)
	balloonMMIOWrite(t, b, regStatus, operatingNormally)
	if h.ready != 1 {
		t.Fatal("handler did not start after reset and renegotiation")
	}
}

func TestInvalidGuestStatusReturnsError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   uint32
		write    uint32
		features uint64
		want     string
	}{
		{"needs reset", negotiatingFeatures, configuringQueues | statusNeedsReset, virtio.RequiredFeatures, "invalid status transition"},
		{"status regression", configuringQueues, negotiatingFeatures, virtio.RequiredFeatures, "invalid status transition"},
		{"missing packed rings", configuringQueues, operatingNormally, virtio.RequiredFeatures &^ virtio.FRingPacked, "missing required feature bits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, h, _ := snapshotTestBus(t)
			t.Cleanup(func() {
				if err := b.Close(); err != nil {
					t.Error(err)
				}
			})
			d := b.dev[0]
			d.state.status = tc.status
			d.state.driverFeatures = tc.features
			var data [4]byte
			le.PutUint32(data[:], tc.write)
			_, err := b.HandleMMIO(d.info.Addr+regStatus, data[:], true)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("status error: got %v want %q", err, tc.want)
			}
			if !d.needsReset() || h.ready != 0 {
				t.Fatalf("needsReset=%v handler starts=%d", d.needsReset(), h.ready)
			}
		})
	}
}
