// Package logging configures the process-wide log/slog logger used by kube-vm.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
)

const (
	// FormatJSON emits one JSON object per log record.
	FormatJSON = "json"
	// FormatText emits logfmt-style key=value records.
	FormatText = "text"
)

// Levels lists the accepted --log-level values, most verbose first.
const Levels = "debug, info, warn, error"

// ParseLevel converts a case-insensitive level name into a slog.Level.
// "warning" is accepted as an alias for "warn".
func ParseLevel(value string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("invalid log level %q (want one of: %s)", value, Levels)
	}
}

// NewHandler returns a slog handler writing records at or above level to w.
func NewHandler(w io.Writer, level slog.Leveler, format string) (slog.Handler, error) {
	opts := &slog.HandlerOptions{Level: level}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case FormatJSON, "":
		return slog.NewJSONHandler(w, opts), nil
	case FormatText:
		return slog.NewTextHandler(w, opts), nil
	default:
		return nil, fmt.Errorf("invalid log format %q (want %s or %s)", format, FormatJSON, FormatText)
	}
}

// Setup parses level and format, installs the resulting logger as the slog
// default and returns it.
func Setup(w io.Writer, level, format string) (*slog.Logger, error) {
	lvl, err := ParseLevel(level)
	if err != nil {
		return nil, err
	}
	handler, err := NewHandler(w, lvl, format)
	if err != nil {
		return nil, err
	}
	logger := slog.New(handler)
	slog.SetDefault(logger)
	return logger, nil
}
