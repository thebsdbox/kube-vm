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

// replace redacts secrets written contiguously, then secrets split up by
// terminal escape sequences (colours, erase-line, hyperlinks), which agents
// and tools such as grep --color insert between visible characters.
func (r *Redactor) replace(p []byte) []byte {
	if r.Empty() {
		return p
	}
	p = r.replaceRaw(p)
	if bytes.IndexByte(p, 0x1b) < 0 {
		return p
	}
	return r.replaceVisible(p)
}

func (r *Redactor) replaceRaw(p []byte) []byte {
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

// replaceVisible redacts secrets in the text a terminal would display. Each
// match is replaced, with the escape sequences inside it kept after the
// placeholder so that colours and the cursor still end up in the same state.
func (r *Redactor) replaceVisible(p []byte) []byte {
	text, index, _ := visibleText(p)
	var out []byte
	last := 0
	for v := 0; v < len(text); {
		at, which := -1, -1
		for i, s := range r.secrets {
			if j := bytes.Index(text[v:], s.value); j >= 0 && (at < 0 || j < at) {
				at, which = j, i
			}
		}
		if at < 0 {
			break
		}
		start, end := v+at, v+at+len(r.secrets[which].value)
		out = append(out, p[last:index[start]]...)
		out = append(out, r.secrets[which].placeholder...)
		for k := start; k < end-1; k++ {
			out = append(out, p[index[k]+1:index[k+1]]...)
		}
		last, v = index[end-1]+1, end
	}
	if out == nil {
		return p
	}
	return append(out, p[last:]...)
}

const (
	maxControlSeq = 64   // CSI and other short escape sequences
	maxStringSeq  = 4096 // OSC, DCS, SOS, PM and APC strings
)

// visibleText returns the bytes of p outside escape sequences and the index
// of each in p. incomplete is the start of an escape sequence cut off at the
// end of p, or -1. Sequences longer than the bounds lose only their ESC and
// introducer, so a stream cannot hide text behind an unterminated sequence.
func visibleText(p []byte) (text []byte, index []int, incomplete int) {
	text, index, incomplete = make([]byte, 0, len(p)), make([]int, 0, len(p)), -1
	for i := 0; i < len(p); {
		if p[i] != 0x1b {
			text, index = append(text, p[i]), append(index, i)
			i++
			continue
		}
		n, ok := escapeLen(p[i:])
		if !ok {
			incomplete = i
			break
		}
		i += n
	}
	return text, index, incomplete
}

// escapeLen returns the length of the escape sequence at the start of p
// (which begins with ESC), or ok=false if p ends before the sequence does.
func escapeLen(p []byte) (int, bool) {
	if len(p) < 2 {
		return 1, false
	}
	switch p[1] {
	case '[':
		for i := 2; i < len(p); i++ {
			if i >= maxControlSeq {
				return 2, true
			}
			if c := p[i]; c >= 0x40 && c <= 0x7e {
				return i + 1, true
			} else if c < 0x20 || c > 0x3f {
				return i, true // not a CSI parameter or intermediate: malformed
			}
		}
		return len(p), false
	case ']', 'P', 'X', '^', '_':
		for i := 2; i < len(p); i++ {
			if i >= maxStringSeq {
				return 2, true
			}
			if p[i] == 0x07 {
				return i + 1, true
			}
			if p[i] == 0x1b {
				if i+1 == len(p) {
					break
				}
				if p[i+1] == '\\' {
					return i + 2, true
				}
				return i, true // another escape ends the string, as in terminals
			}
		}
		return len(p), false
	}
	// ESC, intermediates (such as the charset selector in ESC ( B), final.
	for i := 1; i < len(p); i++ {
		if i >= maxControlSeq {
			return 2, true
		}
		if c := p[i]; c >= 0x30 && c <= 0x7e {
			return i + 1, true
		} else if c < 0x20 || c > 0x2f {
			return i, true
		}
	}
	return len(p), false
}

// String redacts a complete string.
func (r *Redactor) String(s string) string { return string(r.replace([]byte(s))) }

// holdback is the length of the tail of p that might still become a secret
// in the next write: the longest suffix that is a proper prefix of a secret,
// either as written or as displayed between escape sequences, or an escape
// sequence that has not finished yet.
func (r *Redactor) holdback(p []byte) int {
	best := suffixPrefix(r.secrets, p)
	if bytes.IndexByte(p, 0x1b) < 0 {
		return best
	}
	text, index, incomplete := visibleText(p)
	if n := suffixPrefix(r.secrets, text); n > 0 {
		best = max(best, len(p)-index[len(text)-n])
	}
	if incomplete >= 0 {
		best = max(best, len(p)-incomplete)
	}
	return best
}

func suffixPrefix(secrets []redaction, p []byte) int {
	best := 0
	for _, s := range secrets {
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
