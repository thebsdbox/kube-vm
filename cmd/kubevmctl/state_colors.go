package main

import (
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// These foreground colours match the default dark theme in webui/frontend.go.
func instanceStateColor(state string) string {
	switch state {
	case "running":
		return "\x1b[38;2;71;217;166m" // #47d9a6
	case "idle":
		return "\x1b[38;2;156;219;255m" // #9cdbff
	case "paused":
		return "\x1b[38;2;255;213;128m" // #ffd580
	case "stopped":
		return "\x1b[38;2;241;132;132m" // #f18484
	default:
		return ""
	}
}

func stateColorsAllowed() bool {
	_, noColor := os.LookupEnv("NO_COLOR")
	return !noColor && os.Getenv("TERM") != "dumb"
}

func terminalStateColors(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && stateColorsAllowed() && term.IsTerminal(int(f.Fd()))
}

// Colour only the STATE cell of a formatted instance table. Inserting ANSI
// sequences after tabwriter has flushed preserves the original column widths.
func colorInstanceStates(table string, enabled bool) string {
	if !enabled || !stateColorsAllowed() {
		return table
	}
	lines := strings.Split(table, "\n")
	for i := 1; i < len(lines); i++ { // Leave the column header uncoloured.
		line := lines[i]
		start := 0
		for start < len(line) && line[start] != ' ' && line[start] != '\t' {
			start++
		}
		for start < len(line) && (line[start] == ' ' || line[start] == '\t') {
			start++
		}
		end := start
		for end < len(line) && line[end] != ' ' && line[end] != '\t' {
			end++
		}
		if color := instanceStateColor(line[start:end]); color != "" {
			lines[i] = line[:start] + color + line[start:end] + "\x1b[0m" + line[end:]
		}
	}
	return strings.Join(lines, "\n")
}