package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Sidecars become visible first; the disk name is the completion marker.
// Every publication is exclusive, including a collision after the build began.
func (s *Server) publish(ctx context.Context, path, name string, signed bool) (err error) {
	suffixes := []string{""}
	if signed {
		suffixes = []string{".manifest", ".sig", ""}
	}
	var published []string
	defer func() {
		if err != nil {
			for _, file := range published {
				_ = s.outputRoot.Remove(file)
			}
		}
	}()
	for _, suffix := range suffixes {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = s.publishFile(ctx, path+suffix, name+suffix); err != nil {
			return err
		}
		published = append(published, name+suffix)
	}
	return nil
}

func (s *Server) publishFile(ctx context.Context, source, name string) error {
	f, err := os.OpenFile(source, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return fmt.Errorf("completed output must be a nonempty regular file")
	}
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	err = unix.Renameat2(unix.AT_FDCWD, source, int(s.outputDir.Fd()), name, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.EXDEV) {
		return err
	}
	if err := s.copyOutput(ctx, f, name); err != nil {
		return err
	}
	_ = os.Remove(source)
	return nil
}

// A private staging directory hides incomplete cross-filesystem copies from
// discovery. Link publishes atomically without replacing any existing entry.
func (s *Server) copyOutput(ctx context.Context, source *os.File, name string) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	stage := ".publish-" + hex.EncodeToString(id[:])
	if err := s.outputRoot.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer s.outputRoot.Remove(stage)
	root, err := s.outputRoot.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	defer root.Remove("image")
	out, err := root.OpenFile("image", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, copyReader{ctx, source})
	err = errors.Join(err, out.Sync(), out.Close())
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.outputRoot.Link(stage+"/image", name)
}

type copyReader struct {
	ctx context.Context
	io.Reader
}

func (r copyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
