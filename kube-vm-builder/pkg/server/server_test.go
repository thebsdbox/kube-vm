package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm-builder/pkg/builder"
	"kube-vm-builder/pkg/imageauth"
	"kube-vm-builder/pkg/protocol"
)

const testToken = "0123456789abcdef0123456789abcdef"

// Use a private directory under the checkout: /tmp's shared ancestors are
// intentionally disallowed for privileged service workspaces and sockets.
func privateDir(t *testing.T) string {
	t.Helper()
	base, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for secureParents(base) != nil {
		parent := filepath.Dir(base)
		if parent == base {
			t.Fatal("no secure directory for service tests")
		}
		base = parent
	}
	dir, err := os.MkdirTemp(base, "builder-test-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	parent := privateDir(t)
	s, err := New(Config{WorkDir: filepath.Join(parent, "work"), ImageDir: filepath.Join(parent, "base-disks"), KeyPath: filepath.Join(parent, "key"), Token: testToken, MaxBytes: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.build = func(ctx context.Context, opts builder.BuildDiskOptions) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := os.Stat(opts.DiskDir)
		if err != nil || st.Mode().Perm() != 0700 {
			return errors.New("insecure job directory")
		}
		io.WriteString(opts.Log, "Docker build output\next4 output\n")
		return os.WriteFile(filepath.Join(opts.DiskDir, opts.DiskImage), []byte("fake completed image"), 0600)
	}
	return s
}

func operation(t *testing.T, s *Server, r protocol.Request) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://builder/api/operate", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler(true).ServeHTTP(rec, req)
	return rec
}

func TestBuildNoCacheForwarding(t *testing.T) {
	for _, noCache := range []bool{false, true} {
		s := newTestServer(t)
		build := s.build
		called := false
		s.build = func(ctx context.Context, opts builder.BuildDiskOptions) error {
			called = true
			if opts.NoCache != noCache {
				t.Errorf("NoCache = %t, want %t", opts.NoCache, noCache)
			}
			return build(ctx, opts)
		}
		rec := operation(t, s, protocol.Request{Action: "build", Name: "disk.img", Tag: "image", Size: "32M", Dockerfile: "FROM scratch", NoCache: noCache})
		if !called || !strings.Contains(rec.Body.String(), `"type":"result"`) {
			t.Fatalf("build failed: %s", rec.Body.String())
		}
	}
}

func TestAuthenticationOriginAndRequestLimits(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/api/operate", "/api/artifacts/disk.img"} {
		req := httptest.NewRequest("POST", "http://builder"+path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		s.Handler(true).ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("%s unauthenticated status %d", path, rec.Code)
		}
	}
	for _, origin := range []string{"http://evil", "null", "https://evil", "ftp://builder", "ws://builder", "http://builder/extra", "http://user@builder"} {
		req := httptest.NewRequest("POST", "http://builder/api/operate", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		s.Handler(true).ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("%s status %d", origin, rec.Code)
		}
	}
	for _, body := range []string{`{"action":"keygen","key_path":"/etc/shadow"}`, `{} {}`, strings.Repeat(" ", protocol.MaxRequestBytes+1)} {
		req := httptest.NewRequest("POST", "http://builder/api/operate", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		s.Handler(true).ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("bad request status %d", rec.Code)
		}
	}
	for _, name := range []string{"../escape", "/root/disk", "disk/x", ".", "disk.sig", "disk.manifest"} {
		rec := operation(t, s, protocol.Request{Action: "build", Name: name, Tag: "image", Size: "32M"})
		if rec.Code != 400 {
			t.Errorf("accepted %q", name)
		}
	}
	for _, size := range []string{"0", "1M", "65M", "9223372036854775807G", "-1G"} {
		rec := operation(t, s, protocol.Request{Action: "build", Name: "disk", Tag: "image", Size: size})
		if rec.Code != 400 {
			t.Errorf("accepted size %q", size)
		}
	}
}

func TestSameHostOriginsRequireTCPAuthentication(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		for _, authenticated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/authenticated=%t", scheme, authenticated), func(t *testing.T) {
				s := newTestServer(t)
				req := httptest.NewRequest("POST", "http://builder/api/operate", strings.NewReader(`{"action":"keygen"}`))
				req.Header.Set("Origin", scheme+"://"+req.Host)
				if authenticated {
					req.Header.Set("Authorization", "Bearer "+testToken)
				}
				rec := httptest.NewRecorder()
				s.Handler(true).ServeHTTP(rec, req)
				want := http.StatusUnauthorized
				if authenticated {
					want = http.StatusOK
				}
				if rec.Code != want {
					t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body.String())
				}
				if authenticated && !strings.Contains(rec.Body.String(), `"type":"result"`) {
					t.Fatalf("operation failed: %s", rec.Body.String())
				}
			})
		}
	}
}

func TestBuildSignDownloadAndNoOverwrite(t *testing.T) {
	s := newTestServer(t)
	rec := operation(t, s, protocol.Request{Action: "keygen"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "public_key") {
		t.Fatal(rec.Body.String())
	}
	private, err := os.ReadFile(s.config.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Body.String(), strings.TrimSpace(string(private))) {
		t.Fatal("private key leaked")
	}
	rec = operation(t, s, protocol.Request{Action: "build", Name: "disk.img", Tag: "image", Size: "32M", Dockerfile: "FROM scratch", Sign: true})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"type":"result"`) || !strings.Contains(rec.Body.String(), "ext4 output") {
		t.Fatal(rec.Body.String())
	}
	if err := imageauth.Verify(filepath.Join(s.config.ImageDir, "disk.img"), s.config.KeyPath+".pub"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"disk.img", "disk.img.manifest", "disk.img.sig"} {
		req := httptest.NewRequest("GET", "http://builder/api/artifacts/"+name, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		out := httptest.NewRecorder()
		s.Handler(true).ServeHTTP(out, req)
		if out.Code != 200 || out.Body.Len() == 0 {
			t.Fatalf("%s: %d", name, out.Code)
		}
	}
	rec = operation(t, s, protocol.Request{Action: "build", Name: "disk.img", Tag: "image", Size: "32M"})
	if !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatal("artifact overwritten")
	}
	rec = operation(t, s, protocol.Request{Action: "sign", Name: "unowned.img"})
	if !strings.Contains(rec.Body.String(), "not owned") {
		t.Fatal("unowned signing accepted")
	}
	rec = operation(t, s, protocol.Request{Action: "keygen"})
	if !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatal("key overwritten")
	}
}

func TestFailuresAreTerminalAndDoNotPublish(t *testing.T) {
	for _, failure := range []string{"Docker error", "unmount failed", "e2fsck reboot required"} {
		t.Run(failure, func(t *testing.T) {
			s := newTestServer(t)
			s.build = func(_ context.Context, opts builder.BuildDiskOptions) error {
				io.WriteString(opts.Log, "stage log\n")
				if err := os.WriteFile(filepath.Join(opts.DiskDir, opts.DiskImage), []byte("partial disk"), 0600); err != nil {
					return err
				}
				return errors.New(failure)
			}
			rec := operation(t, s, protocol.Request{Action: "build", Name: "disk", Tag: "image", Size: "32M"})
			if !strings.Contains(rec.Body.String(), `"type":"error"`) || strings.Contains(rec.Body.String(), `"type":"result"`) {
				t.Fatal(rec.Body.String())
			}
			if len(s.artifacts) != 0 {
				t.Fatal("failed image published")
			}
			files, err := os.ReadDir(s.config.ImageDir)
			if err != nil || len(files) != 0 {
				t.Fatalf("failed build visible in base disks: %v %v", files, err)
			}
			jobs, err := os.ReadDir(filepath.Join(s.config.WorkDir, "jobs"))
			if err != nil || len(jobs) != 1 {
				t.Fatal("failed workspace not quarantined")
			}
		})
	}
}

func TestConcurrencyAndBoundedLogs(t *testing.T) {
	s := newTestServer(t)
	s.busy <- struct{}{}
	rec := operation(t, s, protocol.Request{Action: "keygen"})
	if rec.Code != 409 {
		t.Fatal("concurrent operation allowed")
	}
	<-s.busy
	out := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &eventWriter{w: out, cancel: cancel}
	w.Write(bytes.Repeat([]byte("x"), protocol.MaxLogBytes+100))
	w.Write([]byte("ignored"))
	w.emit(protocol.Event{Type: "error", Message: "terminal"})
	if w.n != protocol.MaxLogBytes || !w.truncated || ctx.Err() != nil {
		t.Fatal("log bounds or flush failure")
	}
	if !strings.Contains(out.Body.String(), "Log limit reached") || !strings.Contains(out.Body.String(), "terminal") {
		t.Fatal("missing terminal event")
	}
}

func TestSocketAndTCPConfigurationSafety(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "builder.sock")
	if err := os.WriteFile(path, []byte("do not remove"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(path); err == nil {
		t.Fatal("existing regular file replaced")
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "do not remove" {
		t.Fatal("existing file changed")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	l, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("socket mode: %v %v", st, err)
	}
	if _, err := ListenUnix(path); err == nil {
		t.Fatal("live socket replaced")
	}
	l.Close()
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(path); err == nil {
		t.Fatal("unsafe parent accepted")
	}
	os.Chmod(dir, 0700)
}

func TestValidateTCP(t *testing.T) {
	for _, tlsEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("TLS=%t", tlsEnabled), func(t *testing.T) {
			for _, address := range []string{"127.0.0.1:9091", "[::1]:9091"} {
				if err := ValidateTCP(address, testToken, tlsEnabled); err != nil {
					t.Errorf("loopback %s: %v", address, err)
				}
			}
			for _, address := range []string{"0.0.0.0:9091", "192.168.1.10:9091", "10.0.0.1:9091", "192.0.2.1:9091", "[::]:9091", "[fd00::1]:9091"} {
				err := ValidateTCP(address, testToken, tlsEnabled)
				if tlsEnabled && err != nil {
					t.Errorf("TLS bind %s: %v", address, err)
				} else if !tlsEnabled && (err == nil || !strings.Contains(err.Error(), "requires HTTPS")) {
					t.Errorf("plaintext bind %s must require HTTPS: %v", address, err)
				}
			}
			for _, address := range []string{":9091", "localhost:9091", "builder.example:9091", "999.0.0.1:9091", "127.0.0.1", "::1:9091", "[invalid]:9091"} {
				if err := ValidateTCP(address, testToken, tlsEnabled); err == nil {
					t.Errorf("accepted invalid address %q", address)
				}
			}
			for _, address := range []string{"127.0.0.1:9091", "[::1]:9091", "0.0.0.0:9091", "[::]:9091", "192.168.1.10:9091"} {
				for _, token := range []string{"", strings.Repeat("x", 31)} {
					if err := ValidateTCP(address, token, tlsEnabled); err == nil {
						t.Errorf("accepted missing/short token on %s", address)
					}
				}
			}
			if err := ValidateTCP("", "", tlsEnabled); err != nil {
				t.Errorf("socket-only configuration: %v", err)
			}
		})
	}
}

func TestWorkspaceRejectsSymlinksAndOpenPermissions(t *testing.T) {
	dir := privateDir(t)
	unsafe := filepath.Join(dir, "unsafe")
	if err := os.Mkdir(unsafe, 0755); err != nil {
		t.Fatal(err)
	}
	if s, err := New(Config{WorkDir: unsafe, MaxBytes: 32 << 20}); err == nil {
		s.Close()
		t.Fatal("unsafe mode accepted")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(unsafe, link); err != nil {
		t.Fatal(err)
	}
	if s, err := New(Config{WorkDir: link, MaxBytes: 32 << 20}); err == nil {
		s.Close()
		t.Fatal("symlink workspace accepted")
	}
}

func TestActualUnixClient(t *testing.T) {
	s := newTestServer(t)
	path := filepath.Join(privateDir(t), "api.sock")
	l, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: s.Handler(false)}
	go httpServer.Serve(l)
	t.Cleanup(func() { httpServer.Close() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport}
	res, err := httpClient.Post("http://builder/api/operate", "application/json", strings.NewReader(`{"action":"keygen"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(res.Status)
	}
}

func TestCapacityAndCancelledOperations(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < protocol.MaxArtifacts-1; i++ {
		name := fmt.Sprintf("old-%d", i)
		if err := os.WriteFile(filepath.Join(s.config.ImageDir, name), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		s.artifacts[name] = false
	}
	rec := operation(t, s, protocol.Request{Action: "build", Name: "signed", Tag: "image", Size: "32M", Sign: true})
	if !strings.Contains(rec.Body.String(), "capacity reached") {
		t.Fatal("sidecars exceed workspace cap")
	}
	clear(s.artifacts)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := httptest.NewRequest("POST", "http://builder/api/operate", strings.NewReader(`{"action":"build","name":"cancelled","tag":"image","size":"32M"}`)).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	s.Handler(true).ServeHTTP(rec, request)
	if !strings.Contains(rec.Body.String(), `"type":"error"`) || len(s.artifacts) != 0 {
		t.Fatal("cancelled operation published")
	}
}

func TestSharedOutputAndPostBuildSigning(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < protocol.MaxArtifacts+1; i++ {
		if err := os.WriteFile(filepath.Join(s.config.ImageDir, fmt.Sprintf("existing-%d", i)), []byte("operator disk"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	operation(t, s, protocol.Request{Action: "keygen"})
	rec := operation(t, s, protocol.Request{Action: "build", Name: "shared", Tag: "image", Size: "32M"})
	if !strings.Contains(rec.Body.String(), `"type":"result"`) {
		t.Fatal(rec.Body.String())
	}
	rec = operation(t, s, protocol.Request{Action: "sign", Name: "shared"})
	if !strings.Contains(rec.Body.String(), `"signed":true`) {
		t.Fatal(rec.Body.String())
	}
	if err := imageauth.Verify(filepath.Join(s.config.ImageDir, "shared"), s.config.KeyPath+".pub"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(s.config.ImageDir, "shared"))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("image permissions: %v %v", st, err)
	}
	rec = operation(t, s, protocol.Request{Action: "sign", Name: "existing-0"})
	if !strings.Contains(rec.Body.String(), "not owned") {
		t.Fatal("preexisting image imported into session")
	}
	req := httptest.NewRequest("GET", "http://builder/api/artifacts/existing-0", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	out := httptest.NewRecorder()
	s.Handler(true).ServeHTTP(out, req)
	if out.Code != 404 {
		t.Fatal("preexisting image downloadable")
	}
}

func TestPublicationCollisionsRollbackOnlyNewFiles(t *testing.T) {
	for _, suffix := range []string{"", ".manifest", ".sig"} {
		t.Run(suffix, func(t *testing.T) {
			s := newTestServer(t)
			operation(t, s, protocol.Request{Action: "keygen"})
			build := s.build
			s.build = func(ctx context.Context, opts builder.BuildDiskOptions) error {
				if err := build(ctx, opts); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(s.config.ImageDir, opts.DiskImage+suffix), []byte("do not overwrite"), 0600)
			}
			rec := operation(t, s, protocol.Request{Action: "build", Name: "collision", Tag: "image", Size: "32M", Sign: true})
			if !strings.Contains(rec.Body.String(), `"type":"error"`) || len(s.artifacts) != 0 {
				t.Fatal(rec.Body.String())
			}
			files, err := os.ReadDir(s.config.ImageDir)
			if err != nil || len(files) != 1 || files[0].Name() != "collision"+suffix {
				t.Fatalf("publication rollback: %v %v", files, err)
			}
			data, err := os.ReadFile(filepath.Join(s.config.ImageDir, "collision"+suffix))
			if err != nil || string(data) != "do not overwrite" {
				t.Fatal("collision changed existing file")
			}
		})
	}
}

func TestOutputDirectorySafety(t *testing.T) {
	parent := privateDir(t)
	safe := filepath.Join(parent, "base-disks")
	if err := os.Mkdir(safe, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(safe, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(safe, link); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{safe, link, filepath.Join(parent, "work"), filepath.Join(parent, "work", "jobs", "mount")} {
		s, err := New(Config{WorkDir: filepath.Join(parent, "work"), ImageDir: output, MaxBytes: 32 << 20})
		if output == safe {
			if err != nil {
				t.Fatal(err)
			}
			s.Close()
		} else if err == nil {
			s.Close()
			t.Fatalf("unsafe output accepted: %s", output)
		}
	}
	if err := os.Chmod(safe, 0777); err != nil {
		t.Fatal(err)
	}
	if s, err := New(Config{WorkDir: filepath.Join(parent, "work"), ImageDir: safe, MaxBytes: 32 << 20}); err == nil {
		s.Close()
		t.Fatal("writable output accepted")
	}
}

func TestOutputRootRemainsPinned(t *testing.T) {
	s := newTestServer(t)
	moved := s.config.ImageDir + "-moved"
	if err := os.Rename(s.config.ImageDir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.config.ImageDir, 0700); err != nil {
		t.Fatal(err)
	}
	operation(t, s, protocol.Request{Action: "keygen"})
	rec := operation(t, s, protocol.Request{Action: "build", Name: "pinned", Tag: "image", Size: "32M"})
	if !strings.Contains(rec.Body.String(), `"type":"result"`) {
		t.Fatal(rec.Body.String())
	}
	rec = operation(t, s, protocol.Request{Action: "sign", Name: "pinned"})
	if !strings.Contains(rec.Body.String(), `"signed":true`) {
		t.Fatal(rec.Body.String())
	}
	if err := imageauth.Verify(filepath.Join(moved, "pinned"), s.config.KeyPath+".pub"); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(s.config.ImageDir)
	if err != nil || len(files) != 0 {
		t.Fatal("output followed a replaced directory")
	}
	req := httptest.NewRequest("GET", "http://builder/api/artifacts/pinned", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	out := httptest.NewRecorder()
	s.Handler(true).ServeHTTP(out, req)
	if out.Code != 200 || out.Body.String() != "fake completed image" {
		t.Fatal("download did not use pinned output")
	}
}

func TestSigningFailureDoesNotPublishCompletedDisk(t *testing.T) {
	s := newTestServer(t)
	rec := operation(t, s, protocol.Request{Action: "build", Name: "unsigned", Tag: "image", Size: "32M", Sign: true})
	if !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatal(rec.Body.String())
	}
	files, err := os.ReadDir(s.config.ImageDir)
	if err != nil || len(files) != 0 || len(s.artifacts) != 0 {
		t.Fatal("failed signing published disk")
	}
}

func TestCopyOutputExclusiveAndCancellation(t *testing.T) {
	s := newTestServer(t)
	path := filepath.Join(s.config.WorkDir, "source")
	if err := os.WriteFile(path, []byte("copied disk"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := s.copyOutput(context.Background(), f, "copied"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.copyOutput(context.Background(), f, "copied"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("copy collision: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.copyOutput(ctx, f, "cancelled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("copy cancellation: %v", err)
	}
	files, err := os.ReadDir(s.config.ImageDir)
	if err != nil || len(files) != 1 || files[0].Name() != "copied" {
		t.Fatalf("copy staging leaked: %v %v", files, err)
	}
	data, err := os.ReadFile(filepath.Join(s.config.ImageDir, "copied"))
	if err != nil || string(data) != "copied disk" {
		t.Fatal("copy changed existing file")
	}
}

type failingResponse struct{ header http.Header }

func (w *failingResponse) Header() http.Header       { return w.header }
func (w *failingResponse) WriteHeader(int)           {}
func (w *failingResponse) Write([]byte) (int, error) { return 0, errors.New("client disconnected") }

func TestDisconnectedLogStreamCancelsJob(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &eventWriter{w: &failingResponse{header: make(http.Header)}, cancel: cancel}
	w.Write([]byte("stage output"))
	if ctx.Err() == nil {
		t.Fatal("disconnected stream did not cancel job")
	}
}
