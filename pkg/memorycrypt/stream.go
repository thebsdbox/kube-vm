package memorycrypt

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const magic = "KVMENC01"
const chunkSize = 64 * 1024
const headerSize = len(magic) + 32 + 32 // magic, key fingerprint, random stream salt

// Each stream gets a separate HMAC-SHA256-derived AES-256 key from a random
// 256-bit salt. Records authenticate the complete header, counter and length.
// A mandatory authenticated zero-length final record prevents truncation.
func streamAEAD(master, header []byte) (cipher.AEAD, error) {
	h := hmac.New(sha256.New, master)
	_, _ = h.Write([]byte("kube-vm memory stream v1\x00"))
	_, _ = h.Write(header)
	key := h.Sum(nil)
	defer clear(key)
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

type plainWriter struct{ io.Writer }

func (plainWriter) Close() error { return nil }

// WriterWithOptions allows an explicit operation-scoped plaintext choice.
// Callers must reject this choice for protected guest memory before calling.
func (m *Manager) WriterWithOptions(w io.Writer, noEncryption bool) (io.WriteCloser, error) {
	if noEncryption {
		return plainWriter{w}, nil
	}
	return m.Writer(w)
}

// RestoreReader selects plaintext input explicitly, or requires authenticated
// input under the configured encryption policy. Opting out NEVER bypasses the
// authentication of an encrypted stream: encrypted input is rejected instead.
func (m *Manager) RestoreReader(r io.Reader, noEncryption bool) (io.Reader, error) {
	br := bufio.NewReader(r)
	if noEncryption {
		prefix, _ := br.Peek(len(magic))
		if bytes.Equal(prefix, []byte(magic)) {
			return nil, errors.New("no_encryption requires a plaintext snapshot; omit it for encrypted input")
		}
		return br, nil
	}
	return m.Reader(br, m.Configured())
}

type encryptWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	header []byte
	index  uint64
	err    error
	closed bool
}

// Writer wraps a destination without ever writing plaintext to it when the
// manager is configured. Close MUST succeed before publishing the file.
func (m *Manager) Writer(w io.Writer) (io.WriteCloser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.dir == "" {
		return plainWriter{w}, nil
	}
	if m.active == "" {
		return nil, errors.New("memory encryption is required but no active key exists")
	}
	master, err := loadKey(m.root, m.active)
	if err != nil {
		return nil, err
	}
	defer clear(master)
	header := make([]byte, headerSize)
	copy(header, magic)
	copy(header[len(magic):], m.active)
	if _, err := rand.Read(header[len(magic)+32:]); err != nil {
		return nil, err
	}
	aead, err := streamAEAD(master, header)
	if err != nil {
		return nil, err
	}
	if err := writeFull(w, header); err != nil {
		return nil, err
	}
	return &encryptWriter{w: w, aead: aead, header: header}, nil
}

func writeFull(w io.Writer, p []byte) error {
	n, err := w.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return err
}

func recordAAD(header []byte, index uint64, size uint32) ([]byte, []byte) {
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[4:], index)
	aad := make([]byte, len(header)+12)
	copy(aad, header)
	binary.BigEndian.PutUint64(aad[len(header):], index)
	binary.BigEndian.PutUint32(aad[len(header)+8:], size)
	return nonce[:], aad
}

func (w *encryptWriter) record(p []byte) error {
	if w.index == ^uint64(0) {
		return errors.New("memory encryption record limit exceeded")
	}
	nonce, aad := recordAAD(w.header, w.index, uint32(len(p)))
	sealed := w.aead.Seal(nil, nonce, p, aad)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(p)))
	if err := writeFull(w.w, length[:]); err != nil {
		return err
	}
	if err := writeFull(w.w, sealed); err != nil {
		return err
	}
	w.index++
	return nil
}

func (w *encryptWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errors.New("memory encryption writer is closed")
	}
	if w.err != nil {
		return 0, w.err
	}
	n := 0
	for len(p) > 0 {
		size := min(len(p), chunkSize)
		if w.err = w.record(p[:size]); w.err != nil {
			return n, w.err
		}
		p = p[size:]
		n += size
	}
	return n, nil
}

func (w *encryptWriter) Close() error {
	if !w.closed && w.err == nil {
		w.err = w.record(nil)
	}
	w.closed = true
	return w.err
}

type decryptReader struct {
	r      *bufio.Reader
	aead   cipher.AEAD
	header []byte
	index  uint64
	buf    []byte
	err    error
}

// IsEncryptedReader reports the format selected by Reader or RestoreReader.
// It describes the envelope, not successful authentication: consumers still
// must read to EOF to validate every record and its terminator.
func IsEncryptedReader(r io.Reader) bool {
	_, encrypted := r.(*decryptReader)
	return encrypted
}

// Reader recognizes encrypted files by their versioned magic. Plaintext legacy
// files are allowed only when requireEncrypted is false. Consumers MUST read to
// EOF to authenticate the final record and reject trailing bytes.
func (m *Manager) Reader(r io.Reader, requireEncrypted bool) (io.Reader, error) {
	br := bufio.NewReader(r)
	prefix, _ := br.Peek(len(magic))
	if !bytes.Equal(prefix, []byte(magic)) {
		if requireEncrypted {
			return nil, errors.New("encrypted memory file required")
		}
		return br, nil
	}
	header := make([]byte, headerSize)
	if _, err := io.ReadFull(br, header); err != nil {
		return nil, fmt.Errorf("read encrypted memory header: %w", err)
	}
	id := string(header[len(magic) : len(magic)+32])
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.dir == "" {
		return nil, errors.New("encrypted memory requires --memory-key-dir")
	}
	master, err := loadKey(m.root, id)
	if err != nil {
		return nil, err
	}
	defer clear(master)
	aead, err := streamAEAD(master, header)
	if err != nil {
		return nil, err
	}
	return &decryptReader{r: br, aead: aead, header: header}, nil
}

func (r *decryptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		clear(r.buf[:n])
		r.buf = r.buf[n:]
		return n, nil
	}
	if r.err != nil {
		return 0, r.err
	}
	r.err = r.next()
	if r.err != nil {
		return 0, r.err
	}
	return r.Read(p)
}

func (r *decryptReader) next() error {
	var length [4]byte
	if _, err := io.ReadFull(r.r, length[:]); err != nil {
		return fmt.Errorf("encrypted memory is truncated: %w", io.ErrUnexpectedEOF)
	}
	size := binary.BigEndian.Uint32(length[:])
	if size > chunkSize || r.index == ^uint64(0) {
		return errors.New("invalid encrypted memory record")
	}
	sealed := make([]byte, int(size)+r.aead.Overhead())
	if _, err := io.ReadFull(r.r, sealed); err != nil {
		return fmt.Errorf("encrypted memory is truncated: %w", io.ErrUnexpectedEOF)
	}
	nonce, aad := recordAAD(r.header, r.index, size)
	plain, err := r.aead.Open(sealed[:0], nonce, sealed, aad)
	if err != nil {
		return errors.New("encrypted memory authentication failed")
	}
	r.index++
	if size == 0 {
		if _, err := r.r.ReadByte(); err != io.EOF {
			return errors.New("encrypted memory has trailing data or an unreadable trailer")
		}
		return io.EOF
	}
	r.buf = plain
	return nil
}
