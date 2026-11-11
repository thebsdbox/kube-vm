package memorycrypt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestWriterPlaintextOptOutWithoutActiveKeyIsOperationScoped(t *testing.T) {
	m, dir := testKeyManager(t, false)
	before, err := m.Manage("status", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Configured() || m.Enabled() || before.Active != "" {
		t.Fatalf("unexpected initial policy: %+v", before)
	}
	plain := bytes.Repeat([]byte("ordinary guest RAM\x00"), 5000)
	var dst bytes.Buffer
	w, err := m.WriterWithOptions(&dst, true)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write(plain); err != nil || n != len(plain) {
		t.Fatalf("plaintext Write: n=%d err=%v", n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dst.Bytes(), plain) {
		t.Fatal("explicit plaintext writer changed guest bytes")
	}
	r, err := m.RestoreReader(bytes.NewReader(dst.Bytes()), true)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("plaintext restore roundtrip: %v", err)
	}
	after, err := m.Manage("status", nil)
	if err != nil || !reflect.DeepEqual(before, after) || !m.Configured() || m.Enabled() {
		t.Fatalf("opt-out changed policy: before=%+v after=%+v err=%v", before, after, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("opt-out created key-manager files: entries=%v err=%v", entries, err)
	}
	dst.Reset()
	if w, err := m.WriterWithOptions(&dst, false); err == nil || w != nil || dst.Len() != 0 {
		t.Fatalf("later default write did not fail closed: writer=%v err=%v bytes=%d", w, err, dst.Len())
	}
	if r, err := m.RestoreReader(bytes.NewReader(plain), false); err == nil || r != nil {
		t.Fatal("plaintext opt-out weakened subsequent default restore")
	}
}

func TestRestoreReaderFormatPolicy(t *testing.T) {
	keyed, _ := testKeyManager(t, true)
	noKey, _ := testKeyManager(t, false)
	legacy := &Manager{}
	plain := []byte("actual snapshot payload")
	valid := encryptForTest(t, keyed, plain, 0)
	tampered := bytes.Clone(valid)
	tampered[len(tampered)-1] ^= 1
	for _, manager := range []struct {
		name       string
		m          *Manager
		configured bool
		canDecrypt bool
	}{
		{"keyed", keyed, true, true},
		{"configured-no-key", noKey, true, false},
		{"legacy", legacy, false, false},
	} {
		t.Run(manager.name, func(t *testing.T) {
			if manager.m.Configured() != manager.configured {
				t.Fatal("Configured disagrees with manager setup")
			}
			for _, input := range []struct {
				name string
				data []byte
			}{
				{"plaintext", plain}, {"encrypted", valid},
				{"tampered", tampered}, {"truncated-header", valid[:len(magic)]},
			} {
				for _, optOut := range []bool{false, true} {
					name := input.name + map[bool]string{false: "/default", true: "/plaintext-opt-out"}[optOut]
					t.Run(name, func(t *testing.T) {
						r, err := manager.m.RestoreReader(bytes.NewReader(input.data), optOut)
						// Encrypted inputs must be rejected at format selection,
						// not merely fail later while decoding ciphertext as gob.
						if optOut && input.name != "plaintext" {
							if err == nil || r != nil || !strings.Contains(err.Error(), "requires a plaintext") {
								t.Fatalf("encrypted opt-out was not rejected: reader=%v err=%v", r, err)
							}
							return
						}
						var got []byte
						if err == nil {
							got, err = io.ReadAll(r) // authenticate the final record
						}
						wantOK := input.name == "plaintext" && (optOut || !manager.configured) ||
							input.name == "encrypted" && !optOut && manager.canDecrypt
						if wantOK {
							if err != nil || !bytes.Equal(got, plain) {
								t.Fatalf("restore mismatch: got=%q err=%v", got, err)
							}
						} else if err == nil {
							t.Fatal("restore accepted forbidden or unauthenticated input")
						}
					})
				}
			}
		})
	}
}

func TestWriterWithOptionsDefaultsAfterPlaintextOptOut(t *testing.T) {
	m, _ := testKeyManager(t, true)
	plain := []byte("one operation does not disable encryption")
	for _, optOut := range []bool{false, true, false} {
		var dst bytes.Buffer
		w, err := m.WriterWithOptions(&dst, optOut)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(plain); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(dst.Bytes(), []byte(magic)) == optOut {
			t.Fatalf("wrong output format for noEncryption=%v", optOut)
		}
		r, err := m.RestoreReader(bytes.NewReader(dst.Bytes()), optOut)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("roundtrip: %v", err)
		}
	}
}

func encryptForTest(t *testing.T, m *Manager, plain []byte, split int) []byte {
	t.Helper()
	var dst bytes.Buffer
	w, err := m.Writer(&dst)
	if err != nil {
		t.Fatal(err)
	}
	if split <= 0 {
		split = max(1, len(plain))
	}
	for off := 0; off < len(plain); {
		end := min(off+split, len(plain))
		if n, err := w.Write(plain[off:end]); err != nil || n != end-off {
			t.Fatalf("Write: n=%d err=%v", n, err)
		}
		off = end
	}
	if n, err := w.Write(nil); n != 0 || err != nil {
		t.Fatalf("empty Write: n=%d err=%v", n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(dst.Bytes())
}

// Always drain: decoding the expected plaintext alone does not authenticate EOF.
func decryptForTest(m *Manager, data []byte, require bool) ([]byte, error) {
	r, err := m.Reader(bytes.NewReader(data), require)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestStreamRoundTrip(t *testing.T) {
	m, _ := testKeyManager(t, true)
	for _, tc := range []struct {
		name  string
		size  int
		split int
	}{
		{"empty", 0, 0},
		{"one-byte", 1, 0},
		{"chunk-boundary", chunkSize, 0},
		{"large", 17*chunkSize + 31, 0},
		{"byte-writes", 1025, 1},
		{"uneven-writes", 3*chunkSize + 17, 997},
		{"split-over-chunk", 5*chunkSize + 3, chunkSize + 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := make([]byte, tc.size)
			for i := range plain {
				plain[i] = byte(i*29 + i/239)
			}
			ciphertext := encryptForTest(t, m, plain, tc.split)
			if !bytes.HasPrefix(ciphertext, []byte(magic)) || len(ciphertext) < headerSize+20 {
				t.Fatal("missing encrypted header or authenticated final record")
			}
			got, err := decryptForTest(m, ciphertext, true)
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("roundtrip mismatch: %v", err)
			}
		})
	}
}

func TestStreamRandomizesEveryEncryption(t *testing.T) {
	m, _ := testKeyManager(t, true)
	plain := bytes.Repeat([]byte("guest-memory-secret-"), 5000)
	a := encryptForTest(t, m, plain, 0)
	b := encryptForTest(t, m, plain, 0)
	if bytes.Equal(a, b) || bytes.Equal(a[len(magic)+32:headerSize], b[len(magic)+32:headerSize]) {
		t.Fatal("identical plaintext reused a stream salt/ciphertext")
	}
	if bytes.Contains(a, plain[:64]) || bytes.Contains(b, plain[:64]) {
		t.Fatal("ciphertext contains plaintext")
	}
	for _, data := range [][]byte{a, b} {
		if got, err := decryptForTest(m, data, true); err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("randomized stream did not decrypt: %v", err)
		}
	}
}

func TestStreamRejectsTamperingAndTruncation(t *testing.T) {
	m, _ := testKeyManager(t, true)
	// Equal-length, distinct records make the reorder test independent of size.
	plain := append(bytes.Repeat([]byte{0x41}, 32), bytes.Repeat([]byte{0x42}, 32)...)
	valid := encryptForTest(t, m, plain, 32)
	const recordSize = 4 + 32 + 16
	mutate := func(offset int) []byte {
		b := bytes.Clone(valid)
		b[offset] ^= 0x01
		return b
	}
	reordered := bytes.Clone(valid)
	copy(reordered[headerSize:], valid[headerSize+recordSize:headerSize+2*recordSize])
	copy(reordered[headerSize+recordSize:], valid[headerSize:headerSize+recordSize])
	cases := map[string][]byte{
		"magic":            mutate(0),
		"key-id":           mutate(len(magic)),
		"salt":             mutate(headerSize - 1),
		"length":           mutate(headerSize + 3),
		"ciphertext":       mutate(headerSize + 4),
		"tag":              mutate(headerSize + recordSize - 1),
		"final-tag":        mutate(len(valid) - 1),
		"missing-final":    bytes.Clone(valid[:len(valid)-20]),
		"trailing-data":    append(bytes.Clone(valid), 0x00),
		"reordered":        reordered,
		"duplicate-record": append(append(bytes.Clone(valid[:headerSize+recordSize]), valid[headerSize:headerSize+recordSize]...), valid[headerSize+recordSize:]...),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := decryptForTest(m, data, true); err == nil {
				t.Fatal("accepted unauthenticated stream")
			}
		})
	}
	// Every prefix, including a complete data record without the end marker,
	// must fail rather than report a successful partial plaintext stream.
	for end := 0; end < len(valid); end++ {
		if _, err := decryptForTest(m, valid[:end], true); err == nil {
			t.Fatalf("accepted truncated stream of %d/%d bytes", end, len(valid))
		}
	}
}

type recordProbeReader struct {
	data            *bytes.Reader
	readsPastLength int
}

func (r *recordProbeReader) Read(p []byte) (int, error) {
	if r.data.Len() == 0 {
		r.readsPastLength++
		return 0, errors.New("must not read oversized record payload")
	}
	return r.data.Read(p)
}

func TestStreamRejectsOversizedRecordBeforeReadingPayload(t *testing.T) {
	m, _ := testKeyManager(t, true)
	header := encryptForTest(t, m, nil, 0)[:headerSize]
	for _, size := range []uint32{chunkSize + 1, 1 << 31, ^uint32(0)} {
		data := append(bytes.Clone(header), make([]byte, 4)...)
		binary.BigEndian.PutUint32(data[headerSize:], size)
		source := &recordProbeReader{data: bytes.NewReader(data)}
		r, err := m.Reader(source, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(r); err == nil {
			t.Fatalf("accepted record size %d", size)
		}
		if source.readsPastLength != 0 {
			t.Fatalf("size %d: read attacker-controlled payload before bounding length", size)
		}
	}
}

func TestStreamMissingAndWrongKeys(t *testing.T) {
	m, dir := testKeyManager(t, true)
	data := encryptForTest(t, m, []byte("secret RAM"), 0)
	other, _ := testKeyManager(t, true)
	for _, manager := range []*Manager{{}, other} {
		if _, err := decryptForTest(manager, data, true); err == nil {
			t.Fatal("decrypted without the stream's key")
		}
	}
	status, err := m.Manage("status", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Point an otherwise intact header at a different, available key. This
	// reaches AEAD authentication rather than failing merely on a missing file.
	next, err := m.Manage("generate", nil)
	if err != nil {
		t.Fatal(err)
	}
	var second string
	for _, key := range next.Keys {
		if key.ID != status.Active {
			second = key.ID
		}
	}
	if second == "" {
		t.Fatal("second key missing")
	}
	wrong := bytes.Clone(data)
	copy(wrong[len(magic):], second)
	if _, err := decryptForTest(m, wrong, true); err == nil {
		t.Fatal("authenticated with the wrong available key")
	}
	removeTestKey(t, dir, status.Active)
	if _, err := decryptForTest(m, data, true); err == nil {
		t.Fatal("decrypted after key removal")
	}
}

func TestStreamLegacyPolicyAndFailClosedWriter(t *testing.T) {
	legacy := []byte("legacy plaintext")
	unconfigured := &Manager{}
	if got := encryptForTest(t, unconfigured, legacy, 3); !bytes.Equal(got, legacy) {
		t.Fatal("unconfigured legacy writer changed plaintext")
	}
	configured, _ := testKeyManager(t, false)
	for _, m := range []*Manager{unconfigured, configured} {
		if got, err := decryptForTest(m, legacy, false); err != nil || !bytes.Equal(got, legacy) {
			t.Fatalf("legacy reader: %v", err)
		}
		if _, err := decryptForTest(m, legacy, true); err == nil {
			t.Fatal("required encryption accepted plaintext")
		}
	}
	var dst bytes.Buffer
	if w, err := configured.Writer(&dst); err == nil || w != nil || dst.Len() != 0 {
		t.Fatalf("configured/no-active manager did not fail closed: writer=%v err=%v bytes=%d", w, err, dst.Len())
	}
}

type shortStreamWriter struct{}

func (shortStreamWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestStreamWriterCloseAndShortWrites(t *testing.T) {
	m, _ := testKeyManager(t, true)
	if _, err := m.Writer(shortStreamWriter{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short header write: %v", err)
	}
	var dst bytes.Buffer
	w, err := m.Writer(&dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	size := dst.Len()
	if err := w.Close(); err != nil || dst.Len() != size {
		t.Fatalf("Close not idempotent: %v", err)
	}
	if n, err := w.Write([]byte("late secret")); n != 0 || err == nil || dst.Len() != size {
		t.Fatal("Write after Close changed the stream")
	}
	// Start a fresh stream and fail only after its header, covering sticky
	// record and Close failures without violating the writer lifecycle.
	w, err = m.Writer(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ew := w.(*encryptWriter)
	ew.w = shortStreamWriter{}
	if _, err := ew.Write([]byte("secret")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short record write: %v", err)
	}
	if n, err := ew.Write([]byte("retry")); n != 0 || !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("record failure not sticky: n=%d err=%v", n, err)
	}
	if err := ew.Close(); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("Close concealed write failure: %v", err)
	}
	w, err = m.Writer(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	w.(*encryptWriter).w = shortStreamWriter{}
	if err := w.Close(); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("Close accepted a short final-record write: %v", err)
	}
}
