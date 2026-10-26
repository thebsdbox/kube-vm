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

// Stage the complete replacement and retain hard-linked originals for rollback.
// Only the commit holds s.mu, keeping downloads available during staging copies.
func (s *Server) publishReplacement(ctx context.Context, path, name string, signed bool) (err error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	stage := ".replace-" + hex.EncodeToString(id[:])
	if err := s.outputRoot.Mkdir(stage, 0700); err != nil {
		return err
	}
	suffixes := []string{".manifest", ".sig", ""}
	originals := make(map[string]bool)
	var changed []string
	locked := false
	defer func() {
		if locked {
			defer s.mu.Unlock()
		}
		if err != nil {
			var rollback error
			for i := len(changed) - 1; i >= 0; i-- {
				suffix := changed[i]
				if originals[suffix] {
					rollback = errors.Join(rollback, s.outputRoot.Rename(stage+"/old"+suffix, name+suffix))
				} else {
					rollback = errors.Join(rollback, s.outputRoot.Remove(name+suffix))
				}
			}
			if rollback != nil {
				err = errors.Join(err, fmt.Errorf("replacement rollback failed; originals retained in %s: %w", stage, rollback))
				return
			}
		}
		for _, suffix := range suffixes {
			_ = s.outputRoot.Remove(stage + "/old" + suffix)
			_ = s.outputRoot.Remove(stage + "/new" + suffix)
		}
		_ = s.outputRoot.Remove(stage)
	}()
	if err := s.publish(ctx, path, stage+"/new", signed); err != nil {
		return err
	}
	s.mu.Lock()
	locked = true
	for _, suffix := range suffixes {
		st, err := s.outputRoot.Lstat(name + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("replacement target must be a regular file")
		}
		if err := s.outputRoot.Link(name+suffix, stage+"/old"+suffix); err != nil {
			return err
		}
		originals[suffix] = true
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Commit sidecars first and disk last, removing stale signatures on unsigned builds.
	for _, suffix := range suffixes {
		if suffix != "" && !signed {
			if !originals[suffix] {
				continue
			}
			err = s.outputRoot.Remove(name + suffix)
		} else {
			err = s.outputRoot.Rename(stage+"/new"+suffix, name+suffix)
		}
		if err != nil {
			return err
		}
		changed = append(changed, suffix)
	}
	s.artifacts[name] = signed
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
