// Package server exposes the same operations over HTTP and a private Unix socket.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"kube-vm-builder/pkg/builder"
	sharedconfig "kube-vm-builder/pkg/config"
	"kube-vm-builder/pkg/frontend"
	"kube-vm-builder/pkg/imageauth"
	"kube-vm-builder/pkg/protocol"

	"golang.org/x/sys/unix"
)

type Config struct {
	WorkDir  string
	ImageDir string // operator-only shared base-disk directory
	KeyPath  string // operator-only configuration; never accepted in requests
	Token    string
	MaxBytes int64
}

type Server struct {
	config     Config
	root       *os.Root
	outputRoot *os.Root
	outputDir  *os.File
	busy       chan struct{}
	mu         sync.RWMutex
	artifacts  map[string]bool
	build      func(context.Context, builder.BuildDiskOptions) error
}

func New(config Config) (*Server, error) {
	if imageauth.Elevated() {
		return nil, fmt.Errorf("setuid/setgid execution is not supported")
	}
	if config.MaxBytes < 16<<20 || config.MaxBytes > 1<<40 {
		return nil, fmt.Errorf("max size must be between 16M and 1T")
	}
	if config.ImageDir == "" {
		config.ImageDir = sharedconfig.DefaultImageDir
	}
	if !filepath.IsAbs(config.WorkDir) || filepath.Clean(config.WorkDir) != config.WorkDir ||
		!filepath.IsAbs(config.ImageDir) || filepath.Clean(config.ImageDir) != config.ImageDir {
		return nil, fmt.Errorf("work and image directories must be clean absolute paths")
	}
	if within(config.ImageDir, config.WorkDir) || within(config.WorkDir, config.ImageDir) {
		return nil, fmt.Errorf("work and image directories must not overlap")
	}
	if err := secureParents(filepath.Dir(config.WorkDir)); err != nil {
		return nil, err
	}
	if err := os.Mkdir(config.WorkDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(config.WorkDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("work directory must be a nonsymlink, owner-only 0700 directory owned by the daemon")
	}
	root, err := os.OpenRoot(config.WorkDir)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{"jobs"} {
		if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			root.Close()
			return nil, err
		}
		st, err := root.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			root.Close()
			return nil, fmt.Errorf("unsafe workspace subdirectory")
		}
	}
	outputRoot, err := sharedconfig.OpenImageDirectory(config.ImageDir)
	if err != nil {
		root.Close()
		return nil, err
	}
	outputDir, err := outputRoot.Open(".")
	if err != nil {
		outputRoot.Close()
		root.Close()
		return nil, err
	}
	return &Server{config: config, root: root, outputRoot: outputRoot, outputDir: outputDir, busy: make(chan struct{}, 1), artifacts: make(map[string]bool), build: builder.BuildDockerDiskImage}, nil
}

func within(path, parent string) bool {
	return parent == "/" || path == parent || strings.HasPrefix(path, parent+string(os.PathSeparator))
}

func (s *Server) Close() error {
	return errors.Join(s.outputDir.Close(), s.outputRoot.Close(), s.root.Close())
}

// Count only this session's outputs, not unrelated operator-provided base disks.
func (s *Server) artifactCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := len(s.artifacts)
	for _, signed := range s.artifacts {
		if signed {
			count += 2
		}
	}
	return count
}

func (s *Server) Handler(tcp bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if frontend.ServeAsset(w, r, false) {
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != r.Host || u.Path != "" || u.User != nil {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if tcp && (len(s.config.Token) < 32 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.config.Token)) != 1) {
			http.Error(w, "bearer token required", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/artifacts/") {
			s.download(w, r)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/operate" {
			http.Error(w, "unsupported API operation", http.StatusMethodNotAllowed)
			return
		}
		select {
		case s.busy <- struct{}{}:
			defer func() { <-s.busy }()
		default:
			http.Error(w, "builder busy", http.StatusConflict)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, protocol.MaxRequestBytes)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var request protocol.Request
		if err := decoder.Decode(&request); err != nil {
			http.Error(w, "invalid or oversized request", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			http.Error(w, "trailing request data", http.StatusBadRequest)
			return
		}
		if err := s.validate(request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
		defer cancel()
		events := &eventWriter{w: w, cancel: cancel}
		result, err := s.operate(ctx, request, events)
		if err != nil {
			events.emit(protocol.Event{Type: "error", Message: err.Error()})
		} else {
			events.emit(result)
		}
	})
}

func (s *Server) validate(r protocol.Request) error {
	switch r.Action {
	case "build":
		if !protocol.ValidName(r.Name) || strings.HasSuffix(r.Name, ".sig") || strings.HasSuffix(r.Name, ".manifest") {
			return fmt.Errorf("invalid artifact name")
		}
		if strings.TrimSpace(r.Tag) == "" || len(r.Tag) > 256 {
			return fmt.Errorf("tag is required (maximum 256 characters)")
		}
		size, err := builder.ParseDiskSize(r.Size)
		if err != nil || size < 16<<20 || size > s.config.MaxBytes {
			return fmt.Errorf("disk size must be between 16M and configured maximum")
		}
	case "sign":
		if !protocol.ValidName(r.Name) {
			return fmt.Errorf("invalid artifact name")
		}
	case "keygen":
	default:
		return fmt.Errorf("unknown action")
	}
	if (r.Sign || r.Action == "sign" || r.Action == "keygen") && s.config.KeyPath == "" {
		return fmt.Errorf("operator has not configured a signing key")
	}
	return nil
}

func (s *Server) operate(ctx context.Context, r protocol.Request, log io.Writer) (protocol.Event, error) {
	result := protocol.Event{Type: "result", Name: r.Name}
	switch r.Action {
	case "keygen":
		if err := imageauth.Keygen(s.config.KeyPath, s.config.KeyPath+".pub"); err != nil {
			return result, err
		}
		pub, err := imageauth.ReadPublicKey(s.config.KeyPath + ".pub")
		result.PublicKey = hex.EncodeToString(pub)
		return result, err
	case "sign":
		s.mu.RLock()
		_, exists := s.artifacts[r.Name]
		s.mu.RUnlock()
		if !exists {
			return result, fmt.Errorf("artifact is not owned by this server session")
		}
		jobs, err := os.ReadDir(filepath.Join(s.config.WorkDir, "jobs"))
		if err != nil {
			return result, err
		}
		if len(jobs)+s.artifactCount()+2 > protocol.MaxArtifacts {
			return result, fmt.Errorf("workspace capacity reached; operator cleanup required")
		}
		fmt.Fprintln(log, "Signing: hashing complete image and writing detached sidecars")
		path := fmt.Sprintf("/proc/self/fd/%d/%s", s.outputDir.Fd(), r.Name)
		if err := imageauth.SignContext(ctx, path, s.config.KeyPath); err != nil {
			return result, err
		}
		s.mu.Lock()
		s.artifacts[r.Name] = true
		s.mu.Unlock()
		result.Signed = true
		return result, nil
	case "build":
		entries, err := os.ReadDir(filepath.Join(s.config.WorkDir, "jobs"))
		if err != nil {
			return result, err
		}
		needed := 1
		if r.Sign {
			needed = 3
		}
		if r.Replace {
			s.mu.RLock()
			signed, exists := s.artifacts[r.Name]
			s.mu.RUnlock()
			if exists {
				needed--
				if signed {
					needed -= 2
				}
			}
		}
		if len(entries)+s.artifactCount()+needed > protocol.MaxArtifacts {
			return result, fmt.Errorf("workspace capacity reached; operator cleanup required")
		}
		for _, suffix := range []string{"", ".manifest", ".sig"} {
			st, err := s.outputRoot.Lstat(r.Name + suffix)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !r.Replace || !st.Mode().IsRegular() {
				return result, fmt.Errorf("artifact already exists or cannot be replaced; enable replacement for regular disk images")
			}
		}
		work, err := os.MkdirTemp(filepath.Join(s.config.WorkDir, "jobs"), "job-")
		if err != nil {
			return result, err
		}
		// A failed unmount must never be followed by RemoveAll of a mounted rootfs.
		// Keep failed workspaces quarantined for explicit operator inspection.
		if err := s.build(ctx, builder.BuildDiskOptions{Tag: r.Tag, Dockerfile: r.Dockerfile, NoCache: r.NoCache, DiskDir: work, DiskImage: r.Name, DiskSize: r.Size, MountDir: filepath.Join(work, "mount"), Log: log}); err != nil {
			fmt.Fprintln(log, "Failed workspace retained for operator inspection; never recursively delete a mounted workspace.")
			return result, err
		}
		path := filepath.Join(work, r.Name)
		if r.Sign {
			fmt.Fprintln(log, "Signing: hashing complete image and writing detached sidecars")
			if err := imageauth.SignContext(ctx, path, s.config.KeyPath); err != nil {
				return result, err
			}
		}
		if r.Replace {
			err = s.publishReplacement(ctx, path, r.Name, r.Sign)
		} else {
			err = s.publish(ctx, path, r.Name, r.Sign)
			if err == nil {
				s.mu.Lock()
				s.artifacts[r.Name] = r.Sign
				s.mu.Unlock()
			}
		}
		if err != nil {
			return result, err
		}
		_ = os.Remove(filepath.Join(work, "mount"))
		_ = os.Remove(work)
		result.Signed = r.Sign
		fmt.Fprintln(log, "Artifact ready: "+r.Name)
		return result, nil
	}
	return result, fmt.Errorf("unknown action")
}

func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/artifacts/")
	base, valid := protocol.ArtifactBase(name)
	if !valid {
		http.Error(w, "invalid artifact", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	signed, exists := s.artifacts[base]
	if !exists || (base != name && !signed) {
		s.mu.RUnlock()
		http.NotFound(w, r)
		return
	}
	f, err := s.outputRoot.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	s.mu.RUnlock()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.Error(w, "invalid artifact", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	http.ServeContent(w, r, name, st.ModTime(), f)
}

type eventWriter struct {
	mu        sync.Mutex
	w         http.ResponseWriter
	cancel    context.CancelFunc
	n         int
	truncated bool
}

func (w *eventWriter) emit(e protocol.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.emitLocked(e)
}
func (w *eventWriter) emitLocked(e protocol.Event) {
	if len(e.Message) > 8192 {
		e.Message = e.Message[:8192] + "\n(message truncated)"
	}
	_ = http.NewResponseController(w.w).SetWriteDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(w.w).Encode(e); err != nil {
		w.cancel()
		return
	}
	if err := http.NewResponseController(w.w).Flush(); err != nil {
		w.cancel()
	}
}
func (w *eventWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	length := len(p)
	for len(p) > 0 && w.n < protocol.MaxLogBytes {
		n := min(len(p), 4096, protocol.MaxLogBytes-w.n)
		w.emitLocked(protocol.Event{Type: "log", Message: string(p[:n])})
		w.n += n
		p = p[n:]
	}
	if len(p) > 0 && !w.truncated {
		w.truncated = true
		w.emitLocked(protocol.Event{Type: "log", Message: "\nLog limit reached; further output omitted.\n"})
	}
	return length, nil
}

// ListenUnix never removes an existing entry. Its parent must be operator-owned
// and not writable by other users.
func ListenUnix(path string) (net.Listener, error) {
	if err := validateSocketPath(path); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("socket path %q exists and is not a socket; refusing to replace it", path)
		}
		if err := probeStaleSocket(path); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("stale socket at %q; stop any builder service and retry with --remove-stale-socket", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect socket %q: %w", path, err)
	}
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "builder-listener")
	defer f.Close()
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		return nil, err
	}
	// Set permissions before listen: there must be no permissive connection
	// window between creating the socket and chmod, even under a loose umask.
	if err := os.Chmod(path, 0600); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	if err := unix.Listen(fd, 128); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	listener, err := net.FileListener(f)
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	listener.(*net.UnixListener).SetUnlinkOnClose(true)
	return listener, nil
}

func validateSocketPath(path string) error {
	if imageauth.Elevated() {
		return fmt.Errorf("setuid/setgid execution refused")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("socket path must be absolute")
	}
	if err := secureParents(filepath.Dir(path)); err != nil {
		return err
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}

	if parent.Mode().Perm()&0022 != 0 || parent.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("socket parent must be owner-controlled and not group/world writable")
	}
	return nil
}

// probeStaleSocket treats only connection refusal as proof of a stale stream
// socket. Permission failures, timeouts and other errors must fail closed.
func probeStaleSocket(path string) error {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("builder socket %q is already accepting connections; stop the running builder before starting another instance", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot confirm socket %q is stale: %w", path, err)
	}
	return nil
}

// RemoveStaleSocket is an explicit operator recovery operation. The builder
// service must be stopped first; do not run it concurrently with a startup.
// It never follows symlinks or removes a non-socket or another owner's socket.
func RemoveStaleSocket(path string) error {
	if err := validateSocketPath(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect socket %q: %w", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("refusing to remove %q: not an operator-owned socket", path)
	}
	if err := probeStaleSocket(path); err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("reinspect socket %q: %w", path, err)
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("socket %q changed during inspection; refusing to remove it", path)
	}
	return os.Remove(path)
}

func secureParents(path string) error {
	for {
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		owner := st.Sys().(*syscall.Stat_t).Uid
		if !st.IsDir() || st.Mode().Perm()&0022 != 0 || (owner != 0 && owner != uint32(os.Geteuid())) {
			return fmt.Errorf("workspace and socket ancestors must be nonsymlink directories owned by the operator/root and not group/world writable")
		}
		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}
		path = parent
	}
}

func ValidateTCP(address, token string, tlsEnabled bool) error {
	if address == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("HTTP must bind a literal IP address; use explicit 0.0.0.0 or [::] for a wildcard listener")
	}
	if !ip.IsLoopback() && !tlsEnabled {
		return fmt.Errorf("non-loopback HTTP binding requires HTTPS; configure --tls-cert and --tls-key or run kube-vm config init")
	}
	if len(token) < 32 {
		return fmt.Errorf("configure a bearer token of at least 32 random characters using config, KUBEVM_BUILDER_TOKEN, or --token; or disable HTTP with --http=''")
	}
	return nil
}
