package agentic

import (
	"errors"
	"io"
	"os"
	"sync"
	"unicode/utf8"
)

const (
	maxLogBytes   = 8 << 20
	maxReadChunk  = 256 << 10
	truncatedNote = "\n[kube-vm: output truncated at 8 MiB]\n"
)

// logFile is an append-only, size-capped output file read by byte offset.
type logFile struct {
	mu        sync.Mutex
	path      string
	file      *os.File
	size      int64
	truncated bool
	changed   chan struct{}
}

func createLog(path string) (*logFile, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &logFile{path: path, file: f, size: info.Size(), truncated: info.Size() >= maxLogBytes, changed: make(chan struct{})}, nil
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return 0, errors.New("log is closed")
	}
	n := len(p)
	if l.truncated {
		return n, nil
	}
	if room := maxLogBytes - l.size; int64(len(p)) > room {
		p = append(p[:room:room], truncatedNote...)
		l.truncated = true
	}
	written, err := l.file.Write(p)
	l.size += int64(written)
	l.notifyLocked()
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (l *logFile) notifyLocked() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// wait returns a channel closed on the next write or close.
func (l *logFile) wait() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	l.notifyLocked()
	return err
}

// readLog returns data from offset to at most maxReadChunk bytes. Unless the
// log is complete it stops before a split UTF-8 sequence so JSON clients
// never see replacement characters at chunk boundaries.
func readLog(path string, offset int64, complete bool) (string, int64, error) {
	if offset < 0 {
		offset = 0
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", 0, nil
	}
	if err != nil {
		return "", offset, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", offset, err
	}
	if offset > info.Size() {
		offset = info.Size()
	}
	buf := make([]byte, min(info.Size()-offset, maxReadChunk))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", offset, err
	}
	buf = buf[:n]
	if !complete || offset+int64(n) < info.Size() {
		buf = buf[:utf8Boundary(buf)]
	}
	return string(buf), offset + int64(len(buf)), nil
}

// utf8Boundary returns the length of p without a trailing incomplete rune.
func utf8Boundary(p []byte) int {
	for back := 1; back <= utf8.UTFMax && back <= len(p); back++ {
		c := p[len(p)-back]
		if c < 0x80 {
			return len(p)
		}
		if utf8.RuneStart(c) {
			if utf8.FullRune(p[len(p)-back:]) {
				return len(p)
			}
			return len(p) - back
		}
	}
	return len(p)
}
