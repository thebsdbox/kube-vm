// Package guestlog collects log records that kube-vm-init sends from inside
// the guest over a virtio-vsock stream to the host.
//
// The wire format is newline-delimited JSON objects as written by
// log/slog's JSON handler: "time", "level" and "msg" keys plus arbitrary
// attributes. Lines that are not JSON objects are kept as plain messages. All
// guest-supplied data is untrusted: lines, attributes and connections are
// bounded, and control characters are replaced before records are stored.
package guestlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultLimit is the number of records retained per VM.
	DefaultLimit = 500
	// MaxLineBytes bounds one guest record, including its newline.
	MaxLineBytes = 8 << 10
	// MaxConnections bounds concurrent guest log streams per VM.
	MaxConnections = 8
	maxAttrs       = 32
	maxKeyBytes    = 64
	maxLevelBytes  = 16
	maxDepth       = 4
)

// Entry is one guest log record.
type Entry struct {
	// Seq increases by one for every record accepted from the guest.
	Seq uint64 `json:"seq"`
	// Received is the host time at which the record arrived.
	Received time.Time `json:"received"`
	// Time is the guest-reported timestamp (RFC 3339), when valid.
	Time    string `json:"time,omitempty"`
	Level   string `json:"level"`
	Message string `json:"msg"`
	// Attrs holds the remaining record attributes. Nested groups are
	// flattened with "." and non-string values are JSON encoded.
	Attrs map[string]string `json:"attrs,omitempty"`
	// Truncated reports that the guest line exceeded MaxLineBytes.
	Truncated bool `json:"truncated,omitempty"`
}

// Snapshot is a view of the records retained for one VM.
type Snapshot struct {
	// Enabled reports whether the VM was started with a guest log channel.
	Enabled bool `json:"enabled"`
	// Port is the host vsock port the guest connects to.
	Port uint32 `json:"port,omitempty"`
	// Started identifies the buffer: it changes when the UID is started
	// again, so clients following with "after" know to reset their cursor.
	Started time.Time `json:"started"`
	Entries []Entry   `json:"entries"`
	// Dropped counts records evicted from the buffer since the VM started.
	Dropped uint64 `json:"dropped,omitempty"`
	// Next is the cursor to pass as "after" to receive only newer records.
	Next uint64 `json:"next"`
}

// Buffer is a bounded, concurrency-safe ring of guest log records.
type Buffer struct {
	mu      sync.Mutex
	limit   int
	entries []Entry
	seq     uint64
	dropped uint64
	conns   int
	port    uint32
	started time.Time
	now     func() time.Time
}

// NewBuffer returns a buffer retaining up to limit records (DefaultLimit if
// limit is not positive).
func NewBuffer(limit int) *Buffer {
	if limit <= 0 {
		limit = DefaultLimit
	}
	return &Buffer{limit: limit, started: time.Now().UTC(), now: time.Now}
}

// SetPort records that the guest log channel is enabled on a host vsock port.
func (b *Buffer) SetPort(port uint32) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.port = port
	b.mu.Unlock()
}

// Serve reads newline-delimited records from one guest stream until EOF and
// closes conn. Streams beyond MaxConnections are closed immediately.
func (b *Buffer) Serve(conn net.Conn) {
	defer conn.Close()
	if b == nil || !b.acquire() {
		return
	}
	defer b.release()
	r := bufio.NewReaderSize(conn, MaxLineBytes)
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			b.AddLine(line, true)
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			if err != nil {
				return
			}
			continue
		}
		if len(line) > 0 {
			b.AddLine(line, false)
		}
		if err != nil {
			return
		}
	}
}

func (b *Buffer) acquire() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns >= MaxConnections {
		return false
	}
	b.conns++
	return true
}

func (b *Buffer) release() {
	b.mu.Lock()
	b.conns--
	b.mu.Unlock()
}

// AddLine parses and stores one guest line. Blank lines are ignored.
func (b *Buffer) AddLine(line []byte, truncated bool) {
	line = bytes.TrimRight(line, "\r\n")
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	entry := parseLine(line)
	entry.Truncated = truncated
	b.add(entry)
}

func (b *Buffer) add(entry Entry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	entry.Seq = b.seq
	entry.Received = b.now().UTC()
	if len(b.entries) >= b.limit {
		n := len(b.entries) - b.limit + 1
		b.entries = append(b.entries[:0], b.entries[n:]...)
		b.dropped += uint64(n)
	}
	b.entries = append(b.entries, entry)
}

// Snapshot returns retained records with Seq greater than after.
func (b *Buffer) Snapshot(after uint64) Snapshot {
	if b == nil {
		return Snapshot{Entries: []Entry{}}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := Snapshot{Enabled: b.port != 0, Port: b.port, Started: b.started, Dropped: b.dropped, Next: b.seq, Entries: []Entry{}}
	if after > b.seq {
		// A cursor from an earlier boot of the same UID restarts at the oldest record.
		after = 0
	}
	start := sort.Search(len(b.entries), func(i int) bool { return b.entries[i].Seq > after })
	for _, entry := range b.entries[start:] {
		entry.Attrs = cloneAttrs(entry.Attrs)
		out.Entries = append(out.Entries, entry)
	}
	return out
}

func cloneAttrs(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func parseLine(line []byte) Entry {
	var record map[string]json.RawMessage
	if err := json.Unmarshal(line, &record); err != nil || record == nil {
		return Entry{Level: "INFO", Message: clean(string(line), true)}
	}
	entry := Entry{Level: "INFO"}
	if raw, ok := record["msg"]; ok {
		entry.Message = clean(rawString(raw), true)
		delete(record, "msg")
	}
	if raw, ok := record["level"]; ok {
		entry.Level = normalizeLevel(rawString(raw))
		delete(record, "level")
	}
	if raw, ok := record["time"]; ok {
		if t, err := time.Parse(time.RFC3339Nano, rawString(raw)); err == nil {
			entry.Time = t.Format(time.RFC3339Nano)
			delete(record, "time")
		}
	}
	attrs := map[string]string{}
	flatten(attrs, "", record, 0)
	if len(attrs) > 0 {
		entry.Attrs = attrs
	}
	return entry
}

func flatten(out map[string]string, prefix string, record map[string]json.RawMessage, depth int) {
	keys := make([]string, 0, len(record))
	for k := range record {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(out) >= maxAttrs {
			return
		}
		key := truncateUTF8(clean(k, false), maxKeyBytes)
		if key == "" {
			continue
		}
		if prefix != "" {
			key = truncateUTF8(prefix+"."+key, maxKeyBytes)
		}
		raw := record[k]
		var group map[string]json.RawMessage
		if depth < maxDepth && json.Unmarshal(raw, &group) == nil && group != nil {
			flatten(out, key, group, depth+1)
			continue
		}
		out[key] = clean(rawString(raw), true)
	}
}

// rawString returns a JSON string's value, or the compact JSON encoding of
// any other value.
func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) == nil {
		return compact.String()
	}
	return string(raw)
}

func normalizeLevel(level string) string {
	out := strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '+' || r == '-' {
			return r
		}
		return -1
	}, strings.ToUpper(level))
	if out == "" {
		return "INFO"
	}
	if len(out) > maxLevelBytes {
		out = out[:maxLevelBytes]
	}
	return out
}

// clean makes guest text safe to print on a terminal or in a page: invalid
// UTF-8, control characters (other than tab and, optionally, newline) and
// bidirectional overrides are replaced with U+FFFD.
func clean(s string, newlines bool) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	return strings.Map(func(r rune) rune {
		if r == '\t' || (newlines && r == '\n') {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return utf8.RuneError
		}
		return r
	}, s)
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
