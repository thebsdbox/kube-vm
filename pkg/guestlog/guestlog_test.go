package guestlog

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"
)

func fixedBuffer(limit int) *Buffer {
	b := NewBuffer(limit)
	b.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	return b
}

func TestParsesSlogJSONRecords(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&out, nil))
	logger.Error("mount failed", "path", "/mnt", "err", "no such device", slog.Group("dhcp", "iface", "eth0", "attempt", 3), "ok", false)
	b := fixedBuffer(0)
	b.AddLine(out.Bytes(), false)
	snap := b.Snapshot(0)
	if len(snap.Entries) != 1 {
		t.Fatalf("entries: %+v", snap.Entries)
	}
	e := snap.Entries[0]
	if e.Seq != 1 || e.Level != "ERROR" || e.Message != "mount failed" || e.Time == "" || !e.Received.Equal(b.now()) {
		t.Fatalf("entry: %+v", e)
	}
	want := map[string]string{"path": "/mnt", "err": "no such device", "dhcp.iface": "eth0", "dhcp.attempt": "3", "ok": "false"}
	if len(e.Attrs) != len(want) {
		t.Fatalf("attrs: %v", e.Attrs)
	}
	for k, v := range want {
		if e.Attrs[k] != v {
			t.Fatalf("attr %s=%q, want %q (%v)", k, e.Attrs[k], v, e.Attrs)
		}
	}
}

func TestPlainAndMalformedLines(t *testing.T) {
	b := fixedBuffer(0)
	b.AddLine([]byte("plain text from init\r\n"), false)
	b.AddLine([]byte("   \n"), false)
	b.AddLine([]byte(`{"level":"warn\u001b[31m","msg":"x\u001b]0;pwn\u0007y\u202e","time":"not-a-time","\u001bkey":[1, 2]}`), false)
	b.AddLine([]byte(`["array"]`), false)
	b.AddLine([]byte("bad utf8 \xff\n"), false)
	snap := b.Snapshot(0)
	if len(snap.Entries) != 4 {
		t.Fatalf("entries: %+v", snap.Entries)
	}
	if e := snap.Entries[0]; e.Level != "INFO" || e.Message != "plain text from init" {
		t.Fatalf("plain: %+v", e)
	}
	e := snap.Entries[1]
	if e.Level != "WARN31M" || strings.ContainsAny(e.Message, "\x1b\x07\u202e") || e.Time != "" || e.Attrs["time"] != "not-a-time" || e.Attrs["\uFFFDkey"] != "[1,2]" {
		t.Fatalf("sanitized: %+v", e)
	}
	if e := snap.Entries[2]; e.Message != `["array"]` {
		t.Fatalf("array: %+v", e)
	}
	if e := snap.Entries[3]; e.Message != "bad utf8 \uFFFD" {
		t.Fatalf("utf8: %q", e.Message)
	}
}

func TestAttributeBounds(t *testing.T) {
	record := map[string]any{"msg": "many"}
	for i := 0; i < 100; i++ {
		record[strings.Repeat("k", 10)+string(rune('a'+i%26))+strings.Repeat("x", i)] = i
	}
	record["deep"] = map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": map[string]any{"e": 1}}}}}
	line, _ := json.Marshal(record)
	b := fixedBuffer(0)
	b.AddLine(line, false)
	e := b.Snapshot(0).Entries[0]
	if len(e.Attrs) > maxAttrs {
		t.Fatalf("attrs not bounded: %d", len(e.Attrs))
	}
	for k := range e.Attrs {
		if len(k) > maxKeyBytes {
			t.Fatalf("key not bounded: %q", k)
		}
	}
	b = fixedBuffer(0)
	b.AddLine([]byte(`{"msg":"deep","deep":{"a":{"b":{"c":{"d":{"e":1}}}}}}`), false)
	if got := b.Snapshot(0).Entries[0].Attrs["deep.a.b.c.d"]; got != `{"e":1}` {
		t.Fatalf("depth not bounded: %v", b.Snapshot(0).Entries[0].Attrs)
	}
}

func TestRingEvictionAndCursor(t *testing.T) {
	b := fixedBuffer(3)
	for _, msg := range []string{"a", "b", "c", "d", "e"} {
		b.AddLine([]byte(msg), false)
	}
	snap := b.Snapshot(0)
	if snap.Dropped != 2 || snap.Next != 5 || len(snap.Entries) != 3 || snap.Entries[0].Message != "c" || snap.Entries[0].Seq != 3 {
		t.Fatalf("snapshot: %+v", snap)
	}
	if snap := b.Snapshot(4); len(snap.Entries) != 1 || snap.Entries[0].Message != "e" {
		t.Fatalf("after 4: %+v", snap)
	}
	if snap := b.Snapshot(5); len(snap.Entries) != 0 || snap.Next != 5 {
		t.Fatalf("after 5: %+v", snap)
	}
	if snap := b.Snapshot(99); len(snap.Entries) != 3 {
		t.Fatalf("stale cursor: %+v", snap)
	}
	snap.Entries[0].Message = "mutated"
	if b.Snapshot(0).Entries[0].Message != "c" {
		t.Fatal("snapshot aliases buffer")
	}
	if started := NewBuffer(0).Snapshot(0).Started; started.IsZero() || started.Location() != time.UTC {
		t.Fatalf("started = %v", started)
	}
}

func TestServeStreamsAndLongLines(t *testing.T) {
	b := fixedBuffer(0)
	b.SetPort(1025)
	host, guest := net.Pipe()
	done := make(chan struct{})
	go func() {
		b.Serve(host)
		close(done)
	}()
	long := strings.Repeat("x", MaxLineBytes*2)
	go func() {
		_, _ = guest.Write([]byte(`{"level":"ERROR","msg":"first"}` + "\n" + long + "\n" + "tail without newline"))
		_ = guest.Close()
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return at EOF")
	}
	snap := b.Snapshot(0)
	if !snap.Enabled || snap.Port != 1025 || len(snap.Entries) != 3 {
		t.Fatalf("snapshot: %+v", snap)
	}
	if e := snap.Entries[1]; !e.Truncated || len(e.Message) != MaxLineBytes {
		t.Fatalf("long line: truncated=%v len=%d", e.Truncated, len(e.Message))
	}
	if snap.Entries[0].Level != "ERROR" || snap.Entries[2].Message != "tail without newline" {
		t.Fatalf("entries: %+v", snap.Entries)
	}
}

func TestServeLimitsConnections(t *testing.T) {
	b := fixedBuffer(0)
	var guests []net.Conn
	for i := 0; i < MaxConnections; i++ {
		host, guest := net.Pipe()
		guests = append(guests, guest)
		go b.Serve(host)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b.mu.Lock()
		n := b.conns
		b.mu.Unlock()
		if n == MaxConnections {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connections: %d", n)
		}
		time.Sleep(time.Millisecond)
	}
	host, guest := net.Pipe()
	done := make(chan struct{})
	go func() {
		b.Serve(host)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("excess stream was not refused")
	}
	if _, err := guest.Write([]byte("x\n")); err == nil {
		t.Fatal("excess stream still open")
	}
	for _, g := range guests {
		_ = g.Close()
	}
}

func TestNilBuffer(t *testing.T) {
	var b *Buffer
	b.SetPort(1)
	if snap := b.Snapshot(0); snap.Enabled || snap.Entries == nil {
		t.Fatalf("nil snapshot: %+v", snap)
	}
	host, guest := net.Pipe()
	b.Serve(host)
	if _, err := guest.Write([]byte("x")); err == nil {
		t.Fatal("nil buffer left stream open")
	}
}
