package webui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const portSessionLifetime = 15 * time.Minute

var guestRootLink = regexp.MustCompile(`(?i)(\b(?:href|src|action|poster)=["'])(/[^/"'][^"']*|/)(["'])`)

type portSession struct {
	uid, ip string
	port    int
	expires time.Time
}

type portSessions struct {
	mu      sync.Mutex
	entries map[string]portSession
	guestIP func(string) (string, error)
}

func newPortSessions(guestIP func(string) (string, error)) *portSessions {
	return &portSessions{entries: make(map[string]portSession), guestIP: guestIP}
}

func (s *portSessions) manage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodPost:
		if s.guestIP == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "VM port access is unavailable"})
			return
		}
		uid := r.URL.Query().Get("uid")
		port, err := strconv.Atoi(r.URL.Query().Get("port"))
		if uid == "" || err != nil || port < 1 || port > 65535 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "uid and a TCP port from 1 to 65535 are required"})
			return
		}
		ip, err := s.guestIP(uid)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if net.ParseIP(ip) == nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "VM has no valid guest IP"})
			return
		}
		var secret [16]byte
		if _, err := rand.Read(secret[:]); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "could not create port session"})
			return
		}
		id := hex.EncodeToString(secret[:])
		s.mu.Lock()
		for key, entry := range s.entries {
			if time.Now().After(entry.expires) {
				delete(s.entries, key)
			}
		}
		s.entries[id] = portSession{uid: uid, ip: ip, port: port, expires: time.Now().Add(portSessionLifetime)}
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": "/vm-port/" + id + "/"})
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
			return
		}
		s.mu.Lock()
		delete(s.entries, id)
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
	}
}

func (s *portSessions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-forms; frame-ancestors 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	path := strings.TrimPrefix(r.URL.Path, "/vm-port/")
	id, rest, ok := strings.Cut(path, "/")
	if !ok || id == "" || r.URL.RawPath != "" || strings.Contains(rest, "..") {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	entry, found := s.entries[id]
	s.mu.Unlock()
	if !found || !time.Now().Before(entry.expires) {
		http.NotFound(w, r)
		return
	}
	ip, err := s.guestIP(entry.uid)
	if err != nil || ip != entry.ip {
		http.Error(w, "VM is no longer available at this address", http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodConnect || r.Method == http.MethodTrace {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	prefix := "/vm-port/" + id
	if r.Method == http.MethodOptions && r.Header.Get("Origin") == "null" && r.Header.Get("Access-Control-Request-Method") != "" {
		w.Header().Set("Access-Control-Allow-Origin", "null")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Requested-With")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	target := net.JoinHostPort(entry.ip, strconv.Itoa(entry.port))
	proxy := &httputil.ReverseProxy{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", target)
			},
			ResponseHeaderTimeout: 30 * time.Second,
			DisableKeepAlives:     true,
		},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = "http"
			p.Out.URL.Host = target
			p.Out.URL.Path = "/" + rest
			p.Out.URL.RawPath = ""
			p.Out.Host = target
			p.Out.Header.Set("Accept-Encoding", "identity")
			for _, name := range []string{"Authorization", "X-Auth-Token", "Cookie", "Proxy-Authorization", "Referer"} {
				p.Out.Header.Del(name)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Del("Content-Security-Policy")
			resp.Header.Del("Content-Security-Policy-Report-Only")
			resp.Header.Del("X-Frame-Options")
			resp.Header.Del("Clear-Site-Data")
			resp.Header.Del("Strict-Transport-Security")
			resp.Header.Set("Cache-Control", "no-store")
			resp.Header.Set("Referrer-Policy", "no-referrer")
			resp.Header.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms; frame-ancestors 'self'")
			resp.Header.Set("Access-Control-Allow-Origin", "null")
			if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") && resp.Header.Get("Content-Encoding") == "" && resp.Body != nil {
				body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
				if err != nil {
					return err
				}
				if len(body) <= 4<<20 {
					_ = resp.Body.Close()
					rewritten := guestRootLink.ReplaceAll(body, []byte("${1}"+prefix+"${2}${3}"))
					resp.Body = io.NopCloser(bytes.NewReader(rewritten))
					resp.ContentLength = int64(len(rewritten))
					resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
					resp.Header.Del("ETag")
				} else {
					resp.Body = struct {
						io.Reader
						io.Closer
					}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
				}
			}
			if location := resp.Header.Get("Location"); location != "" {
				u, err := url.Parse(location)
				if err != nil {
					return fmt.Errorf("invalid guest redirect: %w", err)
				}
				u = resp.Request.URL.ResolveReference(u)
				if u.Host != target || u.Scheme != "http" {
					return fmt.Errorf("guest redirect leaves the VM port")
				}
				u.Scheme, u.Host = "", ""
				u.Path = prefix + u.Path
				u.RawPath = ""
				resp.Header.Set("Location", u.String())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, fmt.Sprintf("VM port unavailable: %v", err), http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}
