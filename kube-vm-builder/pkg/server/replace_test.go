package server

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kube-vm-builder/pkg/builder"
	"kube-vm-builder/pkg/imageauth"
	"kube-vm-builder/pkg/protocol"
)

func TestBuildReplacement(t *testing.T) {
	for _, previousSigned := range []bool{false, true} {
		for _, signed := range []bool{false, true} {
			t.Run(fmt.Sprintf("signed-%t-to-%t", previousSigned, signed), func(t *testing.T) {
				s := newTestServer(t)
				operation(t, s, protocol.Request{Action: "keygen"})
				request := protocol.Request{Action: "build", Name: "disk.img", Tag: "reused:tag", Size: "32M", Sign: previousSigned}
				rec := operation(t, s, request)
				if !strings.Contains(rec.Body.String(), `"type":"result"`) {
					t.Fatal(rec.Body.String())
				}
				old, err := os.Open(filepath.Join(s.config.ImageDir, request.Name))
				if err != nil {
					t.Fatal(err)
				}
				defer old.Close()
				oldStat, err := old.Stat()
				if err != nil {
					t.Fatal(err)
				}
				s.build = func(_ context.Context, opts builder.BuildDiskOptions) error {
					if opts.Tag != request.Tag {
						t.Error("Docker tag was not reused")
					}
					return os.WriteFile(filepath.Join(opts.DiskDir, opts.DiskImage), []byte("replacement disk"), 0600)
				}
				request.Replace, request.Sign = true, signed
				rec = operation(t, s, request)
				if !strings.Contains(rec.Body.String(), `"type":"result"`) {
					t.Fatal(rec.Body.String())
				}
				disk := filepath.Join(s.config.ImageDir, request.Name)
				st, err := os.Stat(disk)
				if err != nil || os.SameFile(oldStat, st) || st.Mode().Perm() != 0600 {
					t.Fatalf("replacement must publish a new private inode: %v", err)
				}
				if signed {
					if err := imageauth.Verify(disk, s.config.KeyPath+".pub"); err != nil {
						t.Fatal(err)
					}
				} else {
					for _, suffix := range []string{".manifest", ".sig"} {
						if _, err := os.Lstat(disk + suffix); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("stale signing sidecar retained")
						}
					}
				}
				for _, suffix := range []string{"", ".manifest", ".sig"} {
					req := httptest.NewRequest("GET", "/api/artifacts/"+request.Name+suffix, nil)
					rec := httptest.NewRecorder()
					s.Handler(false).ServeHTTP(rec, req)
					want := 200
					if suffix != "" && !signed {
						want = 404
					}
					if rec.Code != want {
						t.Fatalf("download %s: %d, want %d", suffix, rec.Code, want)
					}
					if suffix == "" && rec.Body.String() != "replacement disk" {
						t.Fatal("download returned old disk")
					}
				}
				files, err := os.ReadDir(s.config.ImageDir)
				want := 1
				if signed {
					want = 3
				}
				if err != nil || len(files) != want {
					t.Fatalf("staging files leaked: %v %v", files, err)
				}
			})
		}
	}
}

func TestReplacementPreservesOriginalOnFailure(t *testing.T) {
	for _, failure := range []string{"build", "sign", "publish", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			s := newTestServer(t)
			for _, suffix := range []string{"", ".manifest", ".sig"} {
				if err := os.WriteFile(filepath.Join(s.config.ImageDir, "disk"+suffix), []byte("old"+suffix), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s.artifacts["disk"] = true
			if failure == "build" || failure == "sign" {
				s.build = func(_ context.Context, opts builder.BuildDiskOptions) error {
					if failure == "build" {
						return errors.New("build failed")
					}
					return os.WriteFile(filepath.Join(opts.DiskDir, opts.DiskImage), []byte("new"), 0600)
				}
				rec := operation(t, s, protocol.Request{Action: "build", Name: "disk", Tag: "image", Size: "32M", Replace: true, Sign: failure == "sign"})
				if !strings.Contains(rec.Body.String(), `"type":"error"`) {
					t.Fatal("expected failed replacement")
				}
			} else {
				work := t.TempDir()
				path := filepath.Join(work, "disk")
				for _, suffix := range []string{"", ".manifest"} {
					if err := os.WriteFile(path+suffix, []byte("new"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if failure == "cancel" {
					cancel()
				}
				if err := s.publishReplacement(ctx, path, "disk", true); err == nil {
					t.Fatal("accepted incomplete or cancelled publication")
				}
			}
			for _, suffix := range []string{"", ".manifest", ".sig"} {
				data, err := os.ReadFile(filepath.Join(s.config.ImageDir, "disk"+suffix))
				if err != nil || string(data) != "old"+suffix {
					t.Fatalf("original %s lost: %q %v", suffix, data, err)
				}
			}
			if !s.artifacts["disk"] {
				t.Fatal("failed replacement changed signing status")
			}
			files, err := os.ReadDir(s.config.ImageDir)
			if err != nil || len(files) != 3 {
				t.Fatal("failed replacement leaked staging files")
			}
		})
	}
}

func TestReplacementRejectsNonregularTargets(t *testing.T) {
	for _, suffix := range []string{"", ".manifest", ".sig"} {
		for _, directory := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/directory-%t", suffix, directory), func(t *testing.T) {
				s := newTestServer(t)
				target := filepath.Join(s.config.ImageDir, "disk"+suffix)
				var err error
				if directory {
					err = os.Mkdir(target, 0700)
				} else {
					err = os.Symlink(s.config.KeyPath, target)
				}
				if err != nil {
					t.Fatal(err)
				}
				s.build = func(context.Context, builder.BuildDiskOptions) error {
					t.Fatal("unsafe target must be rejected before building")
					return nil
				}
				rec := operation(t, s, protocol.Request{Action: "build", Name: "disk", Tag: "image", Size: "32M", Replace: true})
				if !strings.Contains(rec.Body.String(), `"type":"error"`) {
					t.Fatal("unsafe replacement accepted")
				}
			})
		}
	}
}

func TestReplacementOfPreexistingDiskAndCapacity(t *testing.T) {
	s := newTestServer(t)
	if err := os.WriteFile(filepath.Join(s.config.ImageDir, "disk"), []byte("operator disk"), 0600); err != nil {
		t.Fatal(err)
	}

	request := protocol.Request{Action: "build", Name: "disk", Tag: "image", Size: "32M", Replace: true}
	rec := operation(t, s, request)
	if !strings.Contains(rec.Body.String(), `"type":"result"`) {
		t.Fatal(rec.Body.String())
	}
	for i := 1; i < protocol.MaxArtifacts; i++ {
		s.artifacts[fmt.Sprintf("other-%d", i)] = false
	}
	rec = operation(t, s, request)
	if !strings.Contains(rec.Body.String(), `"type":"result"`) || s.artifactCount() != protocol.MaxArtifacts {
		t.Fatalf("replacement counted twice: %s", rec.Body.String())
	}
}

type stagingContext struct {
	context.Context
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (c *stagingContext) Err() error {
	c.once.Do(func() {
		close(c.entered)
		<-c.release
	})
	return c.Context.Err()
}

func TestReplacementKeepsDownloadsAvailableDuringStaging(t *testing.T) {
	s := newTestServer(t)
	request := protocol.Request{Action: "build", Name: "disk", Tag: "image", Size: "32M"}
	rec := operation(t, s, request)
	if !strings.Contains(rec.Body.String(), `"type":"result"`) {
		t.Fatal(rec.Body.String())
	}
	path := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(path, []byte("new disk"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := &stagingContext{Context: context.Background(), entered: make(chan struct{}), release: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- s.publishReplacement(ctx, path, "disk", false) }()
	<-ctx.entered
	download := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.Handler(false).ServeHTTP(rec, httptest.NewRequest("GET", "/api/artifacts/disk", nil))
		download <- rec
	}()
	var downloaded *httptest.ResponseRecorder
	select {
	case downloaded = <-download:
	case <-time.After(2 * time.Second):
	}
	close(ctx.release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if downloaded == nil {
		<-download
		t.Fatal("download blocked while replacement was staging")
	}
	if downloaded.Code != 200 || downloaded.Body.String() != "fake completed image" {
		t.Fatal("previous disk was not available during staging")
	}
}
