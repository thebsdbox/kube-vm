package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestParseLevel(t *testing.T) {
	for input, want := range map[string]slog.Level{
		"debug": slog.LevelDebug, "INFO": slog.LevelInfo, "": slog.LevelInfo,
		"warn": slog.LevelWarn, "Warning": slog.LevelWarn, " error ": slog.LevelError,
	} {
		got, err := ParseLevel(input)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", input, got, err, want)
		}
	}
	if _, err := ParseLevel("verbose"); err == nil {
		t.Fatal("ParseLevel accepted an unknown level")
	}
}

func TestSetupFiltersBySeverityAndFormat(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	var out bytes.Buffer
	if _, err := Setup(&out, "warn", FormatJSON); err != nil {
		t.Fatal(err)
	}
	slog.Info("hidden")
	slog.Warn("shown", "vm", "a")
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("got %d records, want 1: %q", len(lines), out.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("record is not JSON: %v", err)
	}
	if record["msg"] != "shown" || record["vm"] != "a" || record["level"] != "WARN" {
		t.Fatalf("unexpected record %v", record)
	}

	out.Reset()
	if _, err := Setup(&out, "debug", FormatText); err != nil {
		t.Fatal(err)
	}
	slog.Debug("trace", "vm", "b")
	if got := out.String(); !strings.Contains(got, "level=DEBUG") || !strings.Contains(got, "vm=b") {
		t.Fatalf("unexpected text record %q", got)
	}

	if _, err := Setup(&out, "info", "xml"); err == nil {
		t.Fatal("Setup accepted an unknown format")
	}
}
