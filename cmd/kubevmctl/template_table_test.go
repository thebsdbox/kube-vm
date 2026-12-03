package main

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
)

func templateTableFixtures() []map[string]any {
	return []map[string]any{
		{"name": "shirudo", "source": "saved", "id": "saved-123", "payload": map[string]any{"mem": 2048, "cpu": 2, "nat": true}},
		{"name": "ubuntu2604 (nested virt)", "source": "template", "id": "saved-456", "payload": map[string]any{"tap": "tap0", "kernel": "/boot/bzImage", "base_disk": "/disks/ubuntu.img"}},
		{"name": "saved template", "source": "recent", "id": "recent-789"},
		{"name": "Global Default", "source": "global", "id": "global-default"},
	}
}

func TestTemplateTableAlignment(t *testing.T) {
	items := templateTableFixtures()
	var out bytes.Buffer
	if err := printTemplateTable(&out, items, false); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.ContainsAny(text, "\t\x1b") {
		t.Fatalf("plain table contains tabs or ANSI escapes: %q", text)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != len(items)+1 {
		t.Fatalf("got %d lines, want %d", len(lines), len(items)+1)
	}
	for i, item := range items {
		if !strings.HasPrefix(lines[i+1], item["name"].(string)) {
			t.Errorf("name missing from row: %q", lines[i+1])
		}
		for _, column := range []struct{ header, key string }{{"TYPE", "source"}, {"ID", "id"}} {
			offset := strings.Index(lines[0], column.header)
			if offset < 0 || len(lines[i+1]) <= offset || !strings.HasPrefix(lines[i+1][offset:], item[column.key].(string)) {
				t.Errorf("%s column is not aligned: %q", column.header, lines[i+1])
			}
		}
		offset := strings.Index(lines[0], "SUMMARY")
		if offset < 0 || len(lines[i+1]) <= offset || lines[i+1][offset:] != templateSummary(item["payload"]) {
			t.Errorf("summary is missing or misaligned: %q", lines[i+1])
		}
	}
}

func TestTemplateTableColorsPreserveLayout(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	// An explicitly empty NO_COLOR still disables colours, so remove it here
	// and restore the caller's environment afterwards.
	if value, ok := os.LookupEnv("NO_COLOR"); ok {
		t.Setenv("NO_COLOR", value)
		if err := os.Unsetenv("NO_COLOR"); err != nil {
			t.Fatal(err)
		}
	}
	var plain, colored bytes.Buffer
	items := templateTableFixtures()
	if err := printTemplateTable(&plain, items, false); err != nil {
		t.Fatal(err)
	}
	if err := printTemplateTable(&colored, items, true); err != nil {
		t.Fatal(err)
	}
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	if got := ansi.ReplaceAllString(colored.String(), ""); got != plain.String() {
		t.Fatalf("colours changed the layout:\n%s", got)
	}
	if !strings.Contains(colored.String(), "\x1b[1mNAME\x1b[0m") {
		t.Error("header is not bold")
	}
	for _, item := range items {
		for _, cell := range []struct{ text, color string }{
			{item["name"].(string), instanceStateColor("idle")},
			{item["source"].(string), templateTypeColor(item["source"].(string))},
			{item["id"].(string), "\x1b[90m"},
		} {
			if !strings.Contains(colored.String(), cell.color+cell.text+"\x1b[0m") {
				t.Errorf("cell %q is not coloured correctly", cell.text)
			}
		}
	}
}

func TestTemplateTableColorsDisabled(t *testing.T) {
	for _, env := range []string{"NO_COLOR", "TERM"} {
		t.Run(env, func(t *testing.T) {
			if env == "NO_COLOR" {
				t.Setenv(env, "")
			} else {
				t.Setenv(env, "dumb")
			}
			var out bytes.Buffer
			if err := printTemplateTable(&out, templateTableFixtures(), true); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "\x1b") {
				t.Fatalf("%s was ignored", env)
			}
		})
	}
}
