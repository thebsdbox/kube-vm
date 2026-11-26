package agentic

import (
	"bytes"
	"io"
	"slices"
	"sync"
)

type redaction struct {
	value       []byte
	placeholder []byte
}

// Redactor replaces known secret values with [REDACTED:NAME] placeholders.
type Redactor struct {
	secrets []redaction
	longest int
}

// NewRedactor builds a redactor for name -> value pairs. Values shorter than
// the vault minimum are ignored to avoid redacting ordinary text.
func NewRedactor(values map[string][]byte) *Redactor {
	r := &Redactor{}
	for name, value := range values {
		if len(value) < minSecretBytes {
			continue
		}
		r.secrets = append(r.secrets, redaction{value: bytes.Clone(value), placeholder: []byte("[REDACTED:" + name + "]")})
		r.longest = max(r.longest, len(value))
	}
	// Longest first so a secret containing another is redacted whole.
	slices.SortFunc(r.secrets, func(a, b redaction) int { return len(b.value) - len(a.value) })
	return r
}

// Empty reports whether the redactor has nothing to redact.
func (r *Redactor) Empty() bool { return r == nil || len(r.secrets) == 0 }

func (r *Redactor) replace(p []byte) []byte {
	if r.Empty() {
		return p
	}
	var out []byte
	for {
		at, which := -1, -1
		for i, s := range r.secrets {
			if j := bytes.Index(p, s.value); j >= 0 && (at < 0 || j < at) {
				at, which = j, i
			}
		}
		if at < 0 {
			if out == nil {
				return p
			}
			return append(out, p...)
		}
		out = append(out, p[:at]...)
		out = append(out, r.secrets[which].placeholder...)
		p = p[at+len(r.secrets[which].value):]
	}
}

// String redacts a complete string.
func (r *Redactor) String(s string) string { return string(r.replace([]byte(s))) }

// holdback is the length of the longest suffix of p that is a proper prefix
// of some secret and so might complete in the next write.
func (r *Redactor) holdback(p []byte) int {
	best := 0
	for _, s := range r.secrets {
		for n := min(len(p), len(s.value)-1); n > best; n-- {
			if bytes.HasSuffix(p, s.value[:n]) {
				best = n
				break
			}
		}
	}
	return best
}

// Writer wraps w so that secrets split across writes are still redacted.
// Flush must be called after the final write.
func (r *Redactor) Writer(w io.Writer) *RedactingWriter {
	return &RedactingWriter{r: r, w: w}
}

// RedactingWriter is a streaming redaction filter.
type RedactingWriter struct {
	mu      sync.Mutex
	r       *Redactor
	w       io.Writer
	pending []byte
}

func (rw *RedactingWriter) Write(p []byte) (int, error) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.r.Empty() {
		return rw.w.Write(p)
	}
	rw.pending = append(rw.pending, p...)
	// Only the tail that could still grow into a secret is held back; a
	// complete match can never straddle the emitted prefix and the tail
	// because replace runs before the split.
	replaced := rw.r.replace(rw.pending)
	keep := rw.r.holdback(replaced)
	// replaced may alias pending, so emit before compacting the tail.
	if emit := replaced[:len(replaced)-keep]; len(emit) > 0 {
		if _, err := rw.w.Write(emit); err != nil {
			rw.pending = rw.pending[:0]
			return 0, err
		}
	}
	rw.pending = append(rw.pending[:0], replaced[len(replaced)-keep:]...)
	return len(p), nil
}

// Flush writes any held-back bytes.
func (rw *RedactingWriter) Flush() error {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if len(rw.pending) == 0 {
		return nil
	}
	tail := rw.r.replace(rw.pending)
	rw.pending = nil
	_, err := rw.w.Write(tail)
	return err
}
