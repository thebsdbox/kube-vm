package agentic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	PromptQueued      = "queued"
	PromptRunning     = "running"
	PromptSucceeded   = "succeeded"
	PromptFailed      = "failed"
	PromptCancelled   = "cancelled"
	PromptInterrupted = "interrupted"

	maxPromptBytes      = 64 << 10
	defaultPromptTimout = 30 * 60
	maxPromptTimeout    = 24 * 60 * 60
	maxInteractions     = 500
	maxQueuedPrompts    = 32
)

var modelPattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,100}$`)

// Interaction is one prompt sent to an agent.
type Interaction struct {
	ID          string     `json:"id"`
	Agent       string     `json:"agent"`
	Prompt      string     `json:"prompt"`
	State       string     `json:"state"`
	ExitCode    *int       `json:"exit_code,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	OutputBytes int64      `json:"output_bytes"`
	Actor       string     `json:"actor"`
	Continue    bool       `json:"continue"`
	Model       string     `json:"model,omitempty"`
	TimeoutSec  int        `json:"timeout_sec,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// PromptRequest submits a prompt to an agent in a ready session.
type PromptRequest struct {
	Session    string `json:"session"`
	Agent      string `json:"agent"`
	Prompt     string `json:"prompt"`
	Continue   bool   `json:"continue"`
	Model      string `json:"model"`
	TimeoutSec int    `json:"timeout_sec"`
}

type runningPrompt struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
	log       *logFile
	counter   atomic.Int64
	prompt    string // unredacted, sent to the guest only
}

// countingWriter counts the (redacted) bytes stored in a log.
type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (m *Manager) promptLogPath(session, id string) string {
	return filepath.Join(m.sessionDir(session), "prompts", id+".log")
}

// Prompt queues a prompt. Prompts in a session run one at a time in order.
func (m *Manager) Prompt(actor string, req PromptRequest) (Interaction, error) {
	if req.Prompt == "" || len(req.Prompt) > maxPromptBytes || !utf8.ValidString(req.Prompt) {
		return Interaction{}, fmt.Errorf("prompt must be 1 byte to %d KiB of UTF-8 text", maxPromptBytes>>10)
	}
	if req.Model != "" && !modelPattern.MatchString(req.Model) {
		return Interaction{}, errors.New("model must be 1-100 letters, digits or ._:/-")
	}
	if req.TimeoutSec == 0 {
		req.TimeoutSec = defaultPromptTimout
	}
	if req.TimeoutSec < 10 || req.TimeoutSec > maxPromptTimeout {
		return Interaction{}, fmt.Errorf("timeout_sec must be between 10 and %d", maxPromptTimeout)
	}
	agent, ok := lookupAgent(req.Agent)
	if !ok {
		return Interaction{}, fmt.Errorf("unknown agent %q", req.Agent)
	}
	if req.Continue && !agent.SupportsContinue {
		return Interaction{}, fmt.Errorf("%s does not support continuing a conversation", agent.Name)
	}
	if req.Model != "" && !agent.SupportsModel {
		return Interaction{}, fmt.Errorf("%s does not accept a model override", agent.Name)
	}
	m.mu.Lock()
	s, r, err := m.lookup(req.Session)
	if err == nil && s.State != StateReady {
		err = fmt.Errorf("agent session is %s; prompts need a ready session", s.State)
	}
	if err == nil && !containsString(s.Agents, req.Agent) {
		err = fmt.Errorf("%s is not installed in this session", agent.Name)
	}
	if err == nil && len(r.queue) >= maxQueuedPrompts {
		err = fmt.Errorf("at most %d prompts can be queued", maxQueuedPrompts)
	}
	var log *logFile
	id := newID("p-")
	if err == nil {
		log, err = createLog(m.promptLogPath(s.ID, id))
	}
	if err != nil {
		m.mu.Unlock()
		return Interaction{}, err
	}
	redacted := r.redactor().String(req.Prompt)
	it := Interaction{
		ID: id, Agent: req.Agent, Prompt: redacted, State: PromptQueued, CreatedAt: m.now(), Actor: actor,
		Continue: req.Continue, Model: req.Model, TimeoutSec: req.TimeoutSec,
	}
	s.Interactions = append(s.Interactions, it)
	m.trimInteractionsLocked(s)
	r.prompts[id] = &runningPrompt{log: log, prompt: req.Prompt}
	s.UpdatedAt = it.CreatedAt
	m.saveLocked()
	m.mu.Unlock()
	// Audit before queueing so the submission always precedes execution.
	m.record(s.ID, actor, "prompt.submitted", map[string]any{
		"interaction": id, "agent": req.Agent, "prompt": redacted, "prompt_bytes": len(req.Prompt),
		"continue": req.Continue, "model": req.Model, "timeout_sec": req.TimeoutSec,
	})
	m.mu.Lock()
	r.queue = append(r.queue, id)
	if !r.working {
		r.working = true
		m.wg.Add(1)
		go m.worker(s.ID, r)
	}
	m.mu.Unlock()
	return it, nil
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (m *Manager) trimInteractionsLocked(s *Session) {
	for len(s.Interactions) > maxInteractions {
		old := s.Interactions[0]
		if old.State == PromptQueued || old.State == PromptRunning {
			return
		}
		os.Remove(m.promptLogPath(s.ID, old.ID))
		s.Interactions = s.Interactions[1:]
	}
}

func (m *Manager) interactionLocked(s *Session, id string) *Interaction {
	for i := range s.Interactions {
		if s.Interactions[i].ID == id {
			return &s.Interactions[i]
		}
	}
	return nil
}

func (m *Manager) worker(sessionID string, r *runtime) {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		if len(r.queue) == 0 || r.ctx.Err() != nil {
			r.working = false
			m.mu.Unlock()
			return
		}
		id := r.queue[0]
		r.queue = r.queue[1:]
		m.mu.Unlock()
		m.runPrompt(sessionID, r, id)
	}
}

func (m *Manager) runPrompt(sessionID string, r *runtime, id string) {
	m.mu.Lock()
	s := m.sessions[sessionID]
	p := r.prompts[id]
	var it *Interaction
	if s != nil {
		it = m.interactionLocked(s, id)
	}
	if s == nil || p == nil || it == nil || it.State != PromptQueued {
		m.mu.Unlock()
		return
	}
	now := m.now()
	it.State, it.StartedAt = PromptRunning, &now
	agent, timeout, cont, model := it.Agent, it.TimeoutSec, it.Continue, it.Model
	workdir := s.Workdir
	ctx, cancel := context.WithTimeout(r.ctx, time.Duration(timeout+60)*time.Second)
	p.cancel = cancel
	m.saveLocked()
	m.mu.Unlock()
	defer cancel()

	args := []string{"run", agent, "--id", id, "--timeout", strconv.Itoa(timeout)}
	if cont {
		args = append(args, "--continue")
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if workdir != "" {
		args = append(args, "--workdir", workdir)
	}
	redacting := r.redactor().Writer(&countingWriter{w: p.log, n: &p.counter})
	code, err := m.run(ctx, sessionID, helperCommand(s, false, args...), stringsReader(p.prompt), redacting)
	redacting.Flush()
	p.log.Close()

	finished := m.now()
	state, msg := PromptSucceeded, ""
	switch {
	case p.cancelled.Load():
		state, msg = PromptCancelled, "cancelled"
	case r.ctx.Err() != nil:
		state, msg = PromptInterrupted, "session stopped"
	case errors.Is(err, context.DeadlineExceeded):
		state, msg = PromptFailed, "timed out"
	case err != nil:
		state, msg = PromptFailed, r.redactor().String(err.Error())
	case code != 0:
		state = PromptFailed
		if code == 124 {
			msg = "timed out"
		}
	}
	// Hash what was stored (redacted, possibly capped) so the audit can
	// vouch for the transcript an operator downloads.
	stored := hashFile(p.log.path)
	data := map[string]any{
		"interaction": id, "agent": agent, "state": state, "output_bytes": p.counter.Load(), "output_sha256": stored,
		"duration_ms": finished.Sub(now).Milliseconds(),
	}
	if err == nil {
		data["exit_code"] = code
	}
	if msg != "" {
		data["error"] = msg
	}
	// Audit before publishing the final state so that a client observing a
	// finished prompt always finds its prompt.finished event.
	m.record(sessionID, "system", "prompt.finished", data)
	m.mu.Lock()
	if it = m.interactionLocked(s, id); it != nil {
		it.State, it.FinishedAt, it.Error = state, &finished, msg
		it.OutputBytes = p.counter.Load()
		if err == nil {
			c := code
			it.ExitCode = &c
		}
	}
	delete(r.prompts, id)
	m.saveLocked()
	m.mu.Unlock()
}

func stringsReader(s string) io.Reader { return &stringReader{s: s} }

type stringReader struct{ s string }

func (r *stringReader) Read(p []byte) (int, error) {
	if r.s == "" {
		return 0, io.EOF
	}
	n := copy(p, r.s)
	r.s = r.s[n:]
	return n, nil
}

func hashFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CancelPrompt cancels a queued or running prompt.
func (m *Manager) CancelPrompt(actor, sessionID, id string) error {
	m.mu.Lock()
	s, r, err := m.lookup(sessionID)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	it := m.interactionLocked(s, id)
	if it == nil {
		m.mu.Unlock()
		return fmt.Errorf("prompt %q not found", id)
	}
	switch it.State {
	case PromptQueued:
		for i, q := range r.queue {
			if q == id {
				r.queue = append(r.queue[:i], r.queue[i+1:]...)
				break
			}
		}
		now := m.now()
		it.State, it.FinishedAt, it.Error = PromptCancelled, &now, "cancelled before start"
		if p := r.prompts[id]; p != nil {
			p.log.Close()
			delete(r.prompts, id)
		}
		m.saveLocked()
		m.mu.Unlock()
		m.record(sessionID, actor, "prompt.cancelled", map[string]any{"interaction": id, "while": PromptQueued})
		return nil
	case PromptRunning:
		p := r.prompts[id]
		m.mu.Unlock()
		if p == nil {
			return errors.New("prompt is finishing")
		}
		p.cancelled.Store(true)
		// Signal the guest process group first so the agent stops even though
		// it runs in its own session, then drop the SSH channel.
		ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
		_, _ = m.run(ctx, sessionID, helperCommand(s, false, "cancel", id), nil, io.Discard)
		cancel()
		if p.cancel != nil {
			p.cancel()
		}
		m.record(sessionID, actor, "prompt.cancelled", map[string]any{"interaction": id, "while": PromptRunning})
		return nil
	default:
		m.mu.Unlock()
		return fmt.Errorf("prompt is already %s", it.State)
	}
}

// StreamChunk is a piece of prompt output.
type StreamChunk struct {
	Data        string      `json:"data"`
	Offset      int64       `json:"offset"`
	Done        bool        `json:"done"`
	Interaction Interaction `json:"interaction"`
}

// Stream returns prompt output from offset, waiting briefly for new data.
func (m *Manager) Stream(sessionID, id string, offset int64) (StreamChunk, error) {
	read := func() (StreamChunk, *logFile, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		s, r, err := m.lookup(sessionID)
		if err != nil {
			return StreamChunk{}, nil, err
		}
		it := m.interactionLocked(s, id)
		if it == nil {
			return StreamChunk{}, nil, fmt.Errorf("prompt %q not found", id)
		}
		chunk := StreamChunk{Interaction: *it}
		var live *logFile
		if p := r.prompts[id]; p != nil {
			chunk.Interaction.OutputBytes = p.counter.Load()
			live = p.log
		}
		complete := it.State != PromptQueued && it.State != PromptRunning
		data, next, err := readLog(m.promptLogPath(sessionID, id), offset, complete)
		if err != nil {
			return StreamChunk{}, nil, err
		}
		chunk.Data, chunk.Offset, chunk.Done = data, next, complete && data == ""
		return chunk, live, nil
	}
	chunk, live, err := read()
	if err != nil || chunk.Data != "" || chunk.Done || live == nil {
		return chunk, err
	}
	select {
	case <-live.wait():
	case <-time.After(time.Second):
	}
	chunk, _, err = read()
	return chunk, err
}

// Shell opens an interactive guest shell. The output is redacted and kept
// as a transcript; opening and closing are audited.
func (m *Manager) Shell(actor, sessionID string, cols, rows int) (io.ReadWriteCloser, error) {
	m.mu.Lock()
	s, r, err := m.lookup(sessionID)
	if err == nil && s.State != StateReady && s.State != StateFailed {
		err = fmt.Errorf("agent session is %s", s.State)
	}
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	guest, err := m.guestFor(r.ctx, sessionID)
	if err != nil {
		return nil, err
	}
	shellID := newID("sh-")
	conn, err := guest.Shell(r.ctx, cols, rows)
	if err != nil {
		return nil, err
	}
	transcript, err := createLog(filepath.Join(m.sessionDir(sessionID), shellID+".log"))
	if err != nil {
		conn.Close()
		return nil, err
	}
	m.record(sessionID, actor, "shell.opened", map[string]any{"shell": shellID})
	redactor := r.redactor()
	return &auditedShell{m: m, session: sessionID, actor: actor, id: shellID, conn: conn, transcript: transcript,
		record: redactor.Writer(transcript), redact: redactor, started: m.now()}, nil
}

type auditedShell struct {
	m          *Manager
	session    string
	actor      string
	id         string
	conn       io.ReadWriteCloser
	transcript *logFile
	record     *RedactingWriter
	redact     *Redactor
	started    time.Time
	in, out    atomic.Int64
	pending    []byte
	mu         sync.Mutex
	closed     sync.Once
}

func (a *auditedShell) Read(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) == 0 {
		buf := make([]byte, len(p))
		n, err := a.conn.Read(buf)
		if n > 0 {
			a.out.Add(int64(n))
			// The transcript is redacted across chunk boundaries; the live
			// terminal is redacted per chunk so typed characters are never
			// held back waiting to rule out a secret prefix.
			a.record.Write(buf[:n])
			a.pending = []byte(a.redact.String(string(buf[:n])))
		}
		if len(a.pending) == 0 {
			return 0, err
		}
	}
	n := copy(p, a.pending)
	a.pending = a.pending[n:]
	return n, nil
}

func (a *auditedShell) Write(p []byte) (int, error) {
	a.in.Add(int64(len(p)))
	return a.conn.Write(p)
}

func (a *auditedShell) Close() error {
	a.closed.Do(func() {
		a.conn.Close()
		a.record.Flush()
		a.transcript.Close()
		a.m.record(a.session, a.actor, "shell.closed", map[string]any{
			"shell": a.id, "bytes_in": a.in.Load(), "bytes_out": a.out.Load(),
			"duration_ms": a.m.now().Sub(a.started).Milliseconds(), "transcript_sha256": hashFile(a.transcript.path),
		})
	})
	return nil
}
