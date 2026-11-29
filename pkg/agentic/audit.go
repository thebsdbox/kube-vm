package agentic

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const (
	auditFile        = "audit.jsonl"
	auditMemoryLimit = 10000
	maxAuditLine     = 1 << 20
)

// Event is one timestamped, hash-chained audit record. Hash is the SHA-256 of
// Prev, a newline and the JSON encoding of the event without its hash, so any
// edit, reorder or deletion breaks verification of every later record.
type Event struct {
	Seq     uint64         `json:"seq"`
	Time    time.Time      `json:"time"`
	Session string         `json:"session,omitempty"`
	Actor   string         `json:"actor"`
	Type    string         `json:"type"`
	Data    map[string]any `json:"data,omitempty"`
	Prev    string         `json:"prev"`
	Hash    string         `json:"hash"`
}

type eventBody struct {
	Seq     uint64         `json:"seq"`
	Time    time.Time      `json:"time"`
	Session string         `json:"session,omitempty"`
	Actor   string         `json:"actor"`
	Type    string         `json:"type"`
	Data    map[string]any `json:"data,omitempty"`
	Prev    string         `json:"prev"`
}

func (e Event) computeHash() (string, error) {
	body, err := json.Marshal(eventBody{e.Seq, e.Time, e.Session, e.Actor, e.Type, e.Data, e.Prev})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(e.Prev+"\n"), body...))
	return hex.EncodeToString(sum[:]), nil
}

// VerifyResult reports the integrity of the audit log on disk.
type VerifyResult struct {
	Valid       bool   `json:"valid"`
	Events      uint64 `json:"events"`
	Head        string `json:"head"`
	FirstBadSeq uint64 `json:"first_bad_seq,omitempty"`
	Error       string `json:"error,omitempty"`
}

// AuditLog is an append-only JSON-lines log fsynced after every event.
type AuditLog struct {
	mu     sync.Mutex
	path   string
	file   *os.File
	seq    uint64
	head   string
	recent []Event
	now    func() time.Time
}

// OpenAuditLog opens or creates the audit log in dir and resumes its chain.
func OpenAuditLog(dir string) (*AuditLog, error) {
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	a := &AuditLog{path: dir + string(os.PathSeparator) + auditFile, now: func() time.Time { return time.Now().UTC() }}
	if info, err := os.Lstat(a.path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("%s must be a private regular file (chmod 600)", a.path)
		}
	}
	f, err := os.OpenFile(a.path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	err = scanAudit(f, func(e Event, _ []byte) error {
		a.seq, a.head = e.Seq, e.Hash
		a.remember(e)
		return nil
	})
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("read audit log: %w", err)
	}
	a.file = f
	return a, nil
}

func (a *AuditLog) remember(e Event) {
	a.recent = append(a.recent, e)
	if len(a.recent) > auditMemoryLimit {
		a.recent = append([]Event(nil), a.recent[len(a.recent)-auditMemoryLimit/2:]...)
	}
}

// Append records an event. Data must contain only JSON-compatible values and
// must never contain secret values.
func (a *AuditLog) Append(session, actor, typ string, data map[string]any) (Event, error) {
	if actor == "" {
		actor = "system"
	}
	normalized, err := normalizeData(data)
	if err != nil {
		return Event{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return Event{}, errors.New("audit log is closed")
	}
	e := Event{Seq: a.seq + 1, Time: a.now(), Session: session, Actor: actor, Type: typ, Data: normalized, Prev: a.head}
	if e.Hash, err = e.computeHash(); err != nil {
		return Event{}, err
	}
	line, err := json.Marshal(e)
	if err != nil {
		return Event{}, err
	}
	if _, err := a.file.Write(append(line, '\n')); err != nil {
		return Event{}, err
	}
	if err := a.file.Sync(); err != nil {
		return Event{}, err
	}
	a.seq, a.head = e.Seq, e.Hash
	a.remember(e)
	return e, nil
}

// normalizeData round-trips data through JSON so hashes computed now match
// hashes recomputed from the decoded file.
func normalizeData(data map[string]any) (map[string]any, error) {
	if len(data) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var out map[string]any
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// Events returns up to limit most recent events, oldest first, optionally
// filtered to one session.
func (a *AuditLog) Events(session string, limit int) []Event {
	if limit <= 0 || limit > auditMemoryLimit {
		limit = 500
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Event
	for i := len(a.recent) - 1; i >= 0 && len(out) < limit; i-- {
		if session == "" || a.recent[i].Session == session {
			out = append(out, a.recent[i])
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Verify re-reads the whole file and checks every hash and link.
func (a *AuditLog) Verify() VerifyResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.Open(a.path)
	if err != nil {
		return VerifyResult{Error: err.Error()}
	}
	defer f.Close()
	var result VerifyResult
	prev := ""
	err = scanAudit(f, func(e Event, _ []byte) error {
		if e.Seq != result.Events+1 {
			return &verifyError{e.Seq, fmt.Sprintf("sequence gap: expected %d, found %d", result.Events+1, e.Seq)}
		}
		if e.Prev != prev {
			return &verifyError{e.Seq, fmt.Sprintf("event %d does not link to the previous hash", e.Seq)}
		}
		hash, err := e.computeHash()
		if err != nil || hash != e.Hash {
			return &verifyError{e.Seq, fmt.Sprintf("event %d hash mismatch (record was modified)", e.Seq)}
		}
		prev = e.Hash
		result.Events++
		return nil
	})
	result.Head = prev
	var bad *verifyError
	switch {
	case errors.As(err, &bad):
		result.FirstBadSeq, result.Error = bad.seq, bad.msg
	case err != nil:
		result.FirstBadSeq, result.Error = result.Events+1, err.Error()
	default:
		result.Valid = true
	}
	return result
}

type verifyError struct {
	seq uint64
	msg string
}

func (e *verifyError) Error() string { return e.msg }

func scanAudit(r io.Reader, fn func(Event, []byte) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), maxAuditLine)
	line := 0
	for scanner.Scan() {
		line++
		raw := scanner.Bytes()
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var e Event
		if err := decoder.Decode(&e); err != nil {
			return fmt.Errorf("line %d is not a valid audit record", line)
		}
		if err := fn(e, raw); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// Close closes the log file.
func (a *AuditLog) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return nil
	}
	err := a.file.Close()
	a.file = nil
	return err
}
