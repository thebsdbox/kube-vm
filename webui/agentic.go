package webui

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"kube-vm/pkg/agentic"
	"kube-vm/pkg/agentic/egress"
)

const (
	maxAgentShells     = 16
	agentShellBuffer   = 1 << 20
	agentShellIdleTime = 15 * time.Minute
)

// registerAgentic serves the agentic API. Every endpoint requires a
// configured web token, including the interactive shell, which is kept
// separate from shareable VM consoles.
func registerAgentic(mux *http.ServeMux, manager *agentic.Manager, token string, api func(http.HandlerFunc) http.HandlerFunc) {
	shells := &agentShells{sessions: map[string]*agentShell{}}
	available := func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Cache-Control", "no-store")
		if manager == nil || strings.TrimSpace(token) == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "agentic sessions require a web token and an available agentic store"})
			return false
		}
		if !authorized(r, token) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return false
		}
		return true
	}
	handle := func(path string, methods map[string]http.HandlerFunc) {
		mux.HandleFunc(path, api(func(w http.ResponseWriter, r *http.Request) {
			if !available(w, r) {
				return
			}
			h := methods[r.Method]
			if h == nil {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
				return
			}
			h(w, r)
		}))
	}
	query := func(r *http.Request, key string) string { return strings.TrimSpace(r.URL.Query().Get(key)) }

	handle("/api/v1/agentic", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			overview := manager.Overview()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "catalog": overview.Catalog, "sessions": overview.Sessions,
				"secrets": overview.Secrets, "presets": overview.Presets})
		},
	})
	handle("/api/v1/agentic/secrets", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "secrets": manager.Secrets()})
		},
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Name        string `json:"name"`
				Env         string `json:"env"`
				Description string `json:"description"`
				Value       string `json:"value"`
			}
			if !decodeAgentic(w, r, &req, 128<<10) {
				return
			}
			value := []byte(req.Value)
			secret, err := manager.PutSecret(webActor(r), req.Name, req.Env, req.Description, value)
			clear(value)
			replyAgentic(w, map[string]any{"secret": secret}, err)
		},
		http.MethodDelete: func(w http.ResponseWriter, r *http.Request) {
			replyAgentic(w, map[string]any{}, manager.DeleteSecret(webActor(r), query(r, "name")))
		},
	})
	handle("/api/v1/agentic/sessions", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			if id := query(r, "id"); id != "" {
				session, err := manager.Session(id)
				replyAgentic(w, map[string]any{"session": session}, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sessions": manager.Sessions()})
		},
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			var req agentic.CreateRequest
			if !decodeAgentic(w, r, &req, 1<<20) {
				return
			}
			session, err := manager.Create(webActor(r), req)
			replyAgentic(w, map[string]any{"session": session}, err)
		},
		http.MethodDelete: func(w http.ResponseWriter, r *http.Request) {
			id := query(r, "id")
			shells.closeFor(id)
			replyAgentic(w, map[string]any{}, manager.Delete(webActor(r), id))
		},
	})
	handle("/api/v1/agentic/sessions/inject", map[string]http.HandlerFunc{
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			session, err := manager.Inject(webActor(r), query(r, "id"))
			replyAgentic(w, map[string]any{"session": session}, err)
		},
	})
	handle("/api/v1/agentic/sessions/log", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			offset, ok := offsetParam(w, r)
			if !ok {
				return
			}
			data, next, done, err := manager.ProvisionLog(query(r, "id"), offset)
			replyAgentic(w, map[string]any{"data": data, "offset": next, "done": done}, err)
		},
	})
	handle("/api/v1/agentic/sessions/egress", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			status, err := manager.Egress(query(r, "id"))
			replyAgentic(w, map[string]any{"active": status.Active, "policy": status.Policy, "decisions": status.Decisions, "stats": status.Stats}, err)
		},
		http.MethodPut: func(w http.ResponseWriter, r *http.Request) {
			var policy egress.Policy
			if !decodeAgentic(w, r, &policy, 64<<10) {
				return
			}
			updated, err := manager.SetEgress(webActor(r), query(r, "id"), policy)
			replyAgentic(w, map[string]any{"policy": updated}, err)
		},
	})
	handle("/api/v1/agentic/sessions/models", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			list, err := manager.Models(webActor(r), query(r, "id"), query(r, "agent"), query(r, "refresh") == "1")
			replyAgentic(w, map[string]any{"agent": list.Agent, "models": list.Models, "sources": list.Sources,
				"fetched_at": list.FetchedAt, "cached": list.Cached}, err)
		},
	})
	handle("/api/v1/agentic/sessions/shell", map[string]http.HandlerFunc{
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			id := query(r, "id")
			cols, rows := boundedInt(query(r, "cols"), 120, 20, 500), boundedInt(query(r, "rows"), 32, 5, 200)
			if !shells.reserve() {
				writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "too many open agent shells"})
				return
			}
			conn, err := manager.Shell(webActor(r), id, cols, rows)
			if err != nil {
				shells.release()
				replyAgentic(w, nil, err)
				return
			}
			sid := shells.add(id, conn)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session_id": sid})
		},
	})
	handle("/api/v1/agentic/shell/poll", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			offset, ok := offsetParam(w, r)
			if !ok {
				return
			}
			shell := shells.get(query(r, "id"))
			if shell == nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "agent shell not found"})
				return
			}
			data, closed, next := shell.poll(offset)
			if closed {
				shells.remove(query(r, "id"))
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "closed": closed, "data_b64": base64.StdEncoding.EncodeToString(data), "offset": next})
		},
	})
	handle("/api/v1/agentic/shell/input", map[string]http.HandlerFunc{
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			shell := shells.get(query(r, "id"))
			if shell == nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "agent shell not found"})
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, 8192))
			if err == nil {
				err = shell.write(body)
			}
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		},
	})
	handle("/api/v1/agentic/shell/close", map[string]http.HandlerFunc{
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			shells.remove(query(r, "id"))
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		},
	})
	handle("/api/v1/agentic/prompts", map[string]http.HandlerFunc{
		http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
			var req agentic.PromptRequest
			if !decodeAgentic(w, r, &req, 256<<10) {
				return
			}
			interaction, err := manager.Prompt(webActor(r), req)
			replyAgentic(w, map[string]any{"interaction": interaction}, err)
		},
		http.MethodDelete: func(w http.ResponseWriter, r *http.Request) {
			replyAgentic(w, map[string]any{}, manager.CancelPrompt(webActor(r), query(r, "session"), query(r, "id")))
		},
	})
	handle("/api/v1/agentic/prompts/stream", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			offset, ok := offsetParam(w, r)
			if !ok {
				return
			}
			chunk, err := manager.Stream(query(r, "session"), query(r, "id"), offset)
			replyAgentic(w, map[string]any{"data": chunk.Data, "offset": chunk.Offset, "done": chunk.Done, "interaction": chunk.Interaction}, err)
		},
	})
	handle("/api/v1/agentic/audit", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			limit := boundedInt(query(r, "limit"), 500, 1, 5000)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "events": manager.Audit(query(r, "session"), limit)})
		},
	})
	handle("/api/v1/agentic/audit/verify", map[string]http.HandlerFunc{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			result := manager.VerifyAudit()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "valid": result.Valid, "events": result.Events, "head": result.Head,
				"first_bad_seq": result.FirstBadSeq, "error": result.Error})
		},
	})
}

// webActor identifies a browser client in the audit log.
func webActor(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return "web:" + host
}

func decodeAgentic(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(v)
	if err == nil && decoder.Decode(new(any)) != io.EOF {
		err = errors.New("expected exactly one JSON object")
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request: " + err.Error()})
		return false
	}
	return true
}

func replyAgentic(w http.ResponseWriter, body map[string]any, err error) {
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if body == nil {
		body = map[string]any{}
	}
	body["ok"] = true
	writeJSON(w, http.StatusOK, body)
}

func offsetParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("offset"))
	if raw == "" {
		return 0, true
	}
	offset, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || offset < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "offset must be a non-negative integer"})
		return 0, false
	}
	return offset, true
}

func boundedInt(raw string, def, low, high int) int {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return min(max(n, low), high)
}

// agentShells holds interactive agent shells. Unlike VM consoles they cannot
// be shared and are closed (and their audit record finished) when idle.
type agentShells struct {
	mu       sync.Mutex
	sessions map[string]*agentShell
	reserved int
}

type agentShell struct {
	session  string
	conn     io.ReadWriteCloser
	mu       sync.Mutex
	buf      []byte
	base     int64
	closed   bool
	lastPoll time.Time
	done     chan struct{}
	once     sync.Once
}

func (s *agentShells) reserve() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions)+s.reserved >= maxAgentShells {
		return false
	}
	s.reserved++
	return true
}

func (s *agentShells) release() {
	s.mu.Lock()
	s.reserved--
	s.mu.Unlock()
}

func (s *agentShells) add(session string, conn io.ReadWriteCloser) string {
	shell := &agentShell{session: session, conn: conn, lastPoll: time.Now(), done: make(chan struct{})}
	id := randID()
	s.mu.Lock()
	s.reserved--
	s.sessions[id] = shell
	s.mu.Unlock()
	go shell.pump()
	go s.reap(id, shell)
	return id
}

func (s *agentShells) get(id string) *agentShell {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *agentShells) remove(id string) {
	s.mu.Lock()
	shell := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if shell != nil {
		shell.close()
	}
}

func (s *agentShells) closeFor(session string) {
	s.mu.Lock()
	var ids []string
	for id, shell := range s.sessions {
		if shell.session == session {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.remove(id)
	}
}

func (s *agentShells) reap(id string, shell *agentShell) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-shell.done:
			return
		case <-ticker.C:
			shell.mu.Lock()
			idle := time.Since(shell.lastPoll) > agentShellIdleTime
			shell.mu.Unlock()
			if idle {
				s.remove(id)
				return
			}
		}
	}
}

func (a *agentShell) pump() {
	buf := make([]byte, 4096)
	for {
		n, err := a.conn.Read(buf)
		if n > 0 {
			a.mu.Lock()
			a.buf = append(a.buf, buf[:n]...)
			if len(a.buf) > agentShellBuffer {
				trim := len(a.buf) - agentShellBuffer
				a.buf = append([]byte(nil), a.buf[trim:]...)
				a.base += int64(trim)
			}
			a.mu.Unlock()
		}
		if err != nil {
			a.mu.Lock()
			a.closed = true
			a.mu.Unlock()
			// Close records the end of the shell in the audit log.
			a.close()
			return
		}
	}
}

func (a *agentShell) poll(offset int64) ([]byte, bool, int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastPoll = time.Now()
	start := min(max(offset-a.base, 0), int64(len(a.buf)))
	out := append([]byte(nil), a.buf[start:]...)
	return out, a.closed && start == int64(len(a.buf)), a.base + int64(len(a.buf))
}

func (a *agentShell) write(p []byte) error {
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		return errors.New("agent shell is closed")
	}
	_, err := a.conn.Write(p)
	return err
}

func (a *agentShell) close() {
	a.once.Do(func() {
		a.mu.Lock()
		a.closed = true
		a.mu.Unlock()
		close(a.done)
		_ = a.conn.Close()
	})
}
