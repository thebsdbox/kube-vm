package virtio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"kube-vm/virtio/virtq"
)

func testBalloon(t *testing.T) (*BalloonDevice, *balloonHandler, []byte, *[]uint64) {
	t.Helper()
	mem := bytes.Repeat([]byte{0x5a}, 16*BalloonPageSize)
	discarded := new([]uint64)
	d := &BalloonDevice{
		MemorySize: uint64(len(mem)), Minimum: uint64(len(mem)) / 2,
		MemAt: func(addr uint64, size int) ([]byte, error) {
			if size < 0 || addr > uint64(len(mem)) || uint64(size) > uint64(len(mem))-addr {
				return nil, errors.New("outside RAM")
			}
			return mem[int(addr) : int(addr)+size], nil
		},
		Discard: func(addr uint64, size int) error {
			*discarded = append(*discarded, addr)
			clear(mem[int(addr) : int(addr)+size])
			return nil
		},
	}
	handler, err := d.NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	return d, handler.(*balloonHandler), mem, discarded
}

func balloonPFNs(pages ...uint32) []byte {
	data := make([]byte, 4*len(pages))
	for i, p := range pages {
		binary.LittleEndian.PutUint32(data[4*i:], p)
	}
	return data
}

func TestBalloonInflateDeflateCompletesWithinGate(t *testing.T) {
	d, h, mem, discarded := testBalloon(t)
	copy(mem[128:], balloonPFNs(2, 3))
	ring := []virtq.Desc{{Addr: 128, Len: 8, Flags: virtq.DescFAvail}}
	active := false
	original := d.Discard
	d.Discard = func(addr uint64, size int) error {
		if !active {
			t.Fatal("discard escaped I/O gate")
		}
		return original(addr, size)
	}
	q := virtq.New(ring, nil, nil, virtq.Config{
		MemAt: d.MemAt,
		BeginAccess: func() func() {
			active = true
			return func() { active = false }
		},
	})
	if err := q.WithAccess(func() error { return h.drain(0, q) }); err != nil {
		t.Fatal(err)
	}
	if len(*discarded) != 1 || mem[2*BalloonPageSize] != 0 || mem[3*BalloonPageSize] != 0 || mem[BalloonPageSize] != 0x5a {
		t.Fatalf("unexpected reclaimed pages: %v", *discarded)
	}
	if s := q.Snapshot(); s.AvailIndex != s.UsedIndex || s.AvailWrap != s.UsedWrap {
		t.Fatal("unfinished chain escaped access gate")
	}
	if err := h.changePages(balloonPFNs(2), false); err != nil {
		t.Fatal(err)
	}
	if len(*discarded) != 1 || len(d.pages) != 1 {
		t.Fatal("deflate discarded live memory or retained PFN")
	}
}

func TestBalloonRejectsInvalidPFNsBeforeDiscard(t *testing.T) {
	_, h, _, discarded := testBalloon(t)
	for _, data := range [][]byte{balloonPFNs(2, 99), {1, 2, 3}} {
		if err := h.changePages(data, true); err == nil {
			t.Fatal("invalid balloon buffer accepted")
		}
	}
	if len(*discarded) != 0 {
		t.Fatal("invalid request partially discarded RAM")
	}
}

func TestBalloonTargetAndActualConfig(t *testing.T) {
	d, h, _, _ := testBalloon(t)
	if err := d.SetTarget(d.Minimum); err == nil {
		t.Fatal("target accepted without driver")
	}
	notified := 0
	h.SetConfigNotifier(func() error { notified++; return nil })
	if err := h.Ready(RequiredFeatures&^FIndirectDesc | h.GetFeatures()); err != nil {
		t.Fatal(err)
	}
	for _, memory := range []uint64{d.Minimum - 1, d.MemorySize + BalloonPageSize, d.Minimum + 1} {
		if err := d.SetTarget(memory); err == nil {
			t.Fatalf("invalid target %d accepted", memory)
		}
	}
	if err := d.SetTarget(d.Minimum); err != nil {
		t.Fatal(err)
	}
	cfg := make([]byte, 8)
	if err := h.ReadConfig(cfg, 0); err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(cfg) != 8 || notified != 1 {
		t.Fatalf("config=%v notifications=%d", cfg, notified)
	}
	if err := h.WriteConfig(balloonPFNs(8), 4); err != nil {
		t.Fatal(err)
	}
	if s := d.Status(); s.TargetMemory != d.Minimum || s.ActualMemory != d.Minimum {
		t.Fatalf("incorrect effective memory: %+v", s)
	}
	if err := h.WriteConfig(balloonPFNs(17), 4); err == nil {
		t.Fatal("actual larger than RAM accepted")
	}
	if err := h.WriteConfig(balloonPFNs(0), 0); err == nil {
		t.Fatal("guest overwrote host target")
	}
}

func TestBalloonPackedStatsAndSnapshots(t *testing.T) {
	d, h, _, discarded := testBalloon(t)
	data := make([]byte, 10)
	binary.LittleEndian.PutUint16(data, balloonStatAvailable)
	binary.LittleEndian.PutUint64(data[2:], 1234)
	if err := h.stats(data); err != nil {
		t.Fatal(err)
	}
	if s := d.Status(); s.AvailableMemory != 1234 || time.Since(s.StatsUpdatedAt) > time.Second {
		t.Fatalf("stats=%+v", s)
	}
	if err := h.stats(data[:9]); err == nil {
		t.Fatal("malformed packed stats accepted")
	}
	if err := h.changePages(balloonPFNs(5, 2), true); err != nil {
		t.Fatal(err)
	}
	state := h.SnapshotHandlerState()
	if err := h.ValidateHandlerState(state); err != nil {
		t.Fatal(err)
	}
	*discarded = nil
	if err := h.RestoreHandlerState(state); err != nil {
		t.Fatal(err)
	}
	if len(*discarded) != 2 || !d.Status().StatsUpdatedAt.IsZero() {
		t.Fatal("restore did not reclaim pages or reused stale statistics")
	}
	for _, state := range []string{
		`{"Version":1,"Target":9}`,
		`{"Version":1,"Pages":[2,2]}`,
		`{"Version":1,"Pages":[99]}`,
	} {
		if err := h.ValidateHandlerState([]byte(state)); err == nil {
			t.Fatalf("invalid state accepted: %s", state)
		}
	}
}

func TestBalloonResetAndClose(t *testing.T) {
	d, h, _, _ := testBalloon(t)
	if err := h.Ready(h.GetFeatures()); err != nil {
		t.Fatal(err)
	}

	if err := h.changePages(balloonPFNs(2), true); err != nil {
		t.Fatal(err)
	}
	if err := h.ResetQueues(); err != nil {
		t.Fatal(err)
	}
	if d.Status().Ready || len(d.pages) != 0 {
		t.Fatal("reset retained driver state")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBalloonStatsPollingWaitsForDriverReady(t *testing.T) {
	d, h, mem, _ := testBalloon(t)
	binary.LittleEndian.PutUint16(mem[128:], balloonStatAvailable)
	binary.LittleEndian.PutUint64(mem[130:], 1234)
	ring := []virtq.Desc{{Addr: 128, Len: 10, Flags: virtq.DescFAvail}}
	q := virtq.New(ring, nil, nil, virtq.Config{MemAt: d.MemAt})
	before := q.Snapshot()
	if err := h.handleQueue(2, q); err != nil {
		t.Fatal(err)
	}
	if q.Snapshot() != before || !d.Status().StatsUpdatedAt.IsZero() {
		t.Fatal("polling consumed primed statistics before DRIVER_OK")
	}
	if err := h.Ready(h.GetFeatures()); err != nil {
		t.Fatal(err)
	}
	if err := h.handleQueue(2, q); err != nil {
		t.Fatal(err)
	}
	if q.Snapshot() == before || d.Status().AvailableMemory != 1234 {
		t.Fatal("primed statistics were not processed after DRIVER_OK")
	}
}
