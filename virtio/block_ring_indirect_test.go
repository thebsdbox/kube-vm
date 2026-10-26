package virtio

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"reflect"
	"testing"

	"kube-vm/virtio/virtq"
)

func TestBlockRingReadOverwritesLaterIndirectTable(t *testing.T) {
	h, f := fakeRingHandler(8)
	defer h.Close()
	h.cfg.Metrics = NewBlockMetrics("test", 2<<20, false)
	mem := make([]byte, 4096)
	table := func(header, data, status uint64) []byte {
		out := make([]byte, 48)
		for i, d := range []virtq.Desc{
			{Addr: header, Len: 16},
			{Addr: data, Len: 4},
			{Addr: status, Len: 1, Flags: virtq.DescFWrite},
		} {
			p := out[i*16:]
			binary.LittleEndian.PutUint64(p, d.Addr)
			binary.LittleEndian.PutUint32(p[8:], d.Len)
			binary.LittleEndian.PutUint16(p[14:], d.Flags)
		}
		return out
	}
	oldTable := table(0x300, 0x320, 0x330)
	newTable := table(0x340, 0x360, 0x370)
	copy(mem[0x200:], oldTable)
	copy(f.storage.buf, newTable)
	binary.LittleEndian.PutUint32(mem[0x100:], blkTIn)
	binary.LittleEndian.PutUint32(mem[0x300:], blkTOut)
	binary.LittleEndian.PutUint64(mem[0x308:], 1)
	binary.LittleEndian.PutUint32(mem[0x340:], blkTOut)
	binary.LittleEndian.PutUint64(mem[0x348:], 2)
	copy(mem[0x320:], "old!")
	copy(mem[0x360:], "new!")
	mem[0x180], mem[0x330], mem[0x370] = 0xff, 0xff, 0xff
	ring := []virtq.Desc{
		{Addr: 0x100, Len: 16, Flags: virtq.DescFAvail | virtq.DescFNext},
		{Addr: 0x200, Len: 48, Flags: virtq.DescFAvail | virtq.DescFNext | virtq.DescFWrite},
		{Addr: 0x180, Len: 1, ID: 11, Flags: virtq.DescFAvail | virtq.DescFWrite},
		{Addr: 0x200, Len: 48, ID: 22, Flags: virtq.DescFAvail | virtq.DescFIndirect},
	}
	q := virtq.New(ring, nil, nil, virtq.Config{MemAt: func(addr uint64, size int) ([]byte, error) {
		if addr > uint64(len(mem)) || size < 0 || uint64(size) > uint64(len(mem))-addr {
			return nil, fmt.Errorf("outside guest memory")
		}
		return mem[int(addr) : int(addr)+size], nil
	}})
	if err := h.handle(q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.batches, []int{1, 1}) {
		t.Fatalf("indirect table dependency was not serialized: %v", f.batches)
	}
	if !bytes.Equal(mem[0x200:0x230], newTable) || string(f.storage.buf[1024:1028]) != "new!" ||
		!bytes.Equal(f.storage.buf[512:516], make([]byte, 4)) {
		t.Fatal("later indirect request used stale header or payload descriptors")
	}
	if mem[0x180] != blkSOK || mem[0x370] != blkSOK || mem[0x330] != 0xff ||
		ring[0].ID != 11 || ring[0].Len != 49 || ring[3].ID != 22 || ring[3].Len != 1 {
		t.Fatal("indirect request used stale status descriptor or completion metadata")
	}
	if stats := h.cfg.Metrics.Snapshot(); stats.ReadBytes != 48 || stats.WriteBytes != 4 ||
		stats.CompletedOps != 2 || stats.InFlight != 0 || stats.Errors != 0 {
		t.Fatalf("indirect refresh accounting: %+v", stats)
	}
}
