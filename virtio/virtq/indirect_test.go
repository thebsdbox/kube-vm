package virtq

import (
	"encoding/binary"
	"errors"
	"testing"
)

func TestRefreshIndirectDescriptorsUsesOriginalSource(t *testing.T) {
	mem := make([]byte, 128)
	binary.LittleEndian.PutUint64(mem[64:], 96)
	binary.LittleEndian.PutUint32(mem[72:], 1)
	binary.LittleEndian.PutUint64(mem[80:], 97)
	binary.LittleEndian.PutUint32(mem[88:], 1)
	binary.LittleEndian.PutUint16(mem[94:], DescFWrite)
	ring := []Desc{{Addr: 64, Len: 32, ID: 7, Flags: DescFAvail | DescFIndirect}}
	var memErr error
	q := New(ring, nil, nil, Config{MemAt: func(addr uint64, size int) ([]byte, error) {
		if memErr != nil {
			return nil, memErr
		}
		return mem[int(addr) : int(addr)+size], nil
	}})
	c, err := q.Next()
	if err != nil {
		t.Fatal(err)
	}
	source, ok := c.IndirectTable()
	if !ok || source != ring[0] {
		t.Fatal("original indirect table metadata was not retained")
	}
	c.Desc = append([]Desc(nil), c.Desc...)
	ring[0].Addr = 4096
	binary.LittleEndian.PutUint64(mem[64:], 100)
	if err := c.RefreshDescriptors(); err != nil {
		t.Fatal(err)
	}
	if c.Desc[0].Addr != 100 || len(c.Desc) != 2 {
		t.Fatal("refresh reused copied entries or reread a mutated packed descriptor")
	}
	if refreshed, _ := c.IndirectTable(); refreshed != source {
		t.Fatal("refresh changed original table metadata")
	}
	memErr = errors.New("guest memory unavailable")
	if err := c.RefreshDescriptors(); !errors.Is(err, memErr) {
		t.Fatalf("refresh error=%v", err)
	}
}

func TestDirectDescriptorRefreshIsNoOp(t *testing.T) {
	ring := []Desc{{Addr: 32, Len: 1, Flags: DescFAvail}}
	q := New(ring, nil, nil, Config{})
	c, err := q.Next()
	if err != nil {
		t.Fatal(err)
	}
	if _, indirect := c.IndirectTable(); indirect {
		t.Fatal("direct chain has indirect table metadata")
	}
	if err := c.RefreshDescriptors(); err != nil || len(c.Desc) != 1 || c.Desc[0] != ring[0] {
		t.Fatal("direct refresh changed descriptors")
	}
}
