package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

func templateTypeColor(source string) string {
	switch source {
	case "template":
		return instanceStateColor("running")
	case "saved":
		return instanceStateColor("paused")
	case "global":
		return instanceStateColor("idle")
	case "recent":
		return "\x1b[90m"
	default:
		return ""
	}
}

func printTemplateTable(out io.Writer, templates []map[string]any, colors bool) error {
	rows := [][]string{{"NAME", "TYPE", "ID", "SUMMARY"}}
	for _, item := range templates {
		cells := []string{"", "", "", templateSummary(item["payload"])}
		for i, key := range []string{"name", "source", "id"} {
			if item[key] != nil {
				cells[i] = fmt.Sprint(item[key])
			}
		}
		for i, cell := range cells {
			// Catalog names and paths must not introduce extra table rows or tabs.
			cells[i] = strings.TrimSpace(strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(cell))
			if cells[i] == "" {
				cells[i] = "-"
			}
		}
		rows = append(rows, cells)
	}
	var table strings.Builder
	w := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
	for _, row := range rows {
		fmt.Fprintln(w, strings.Join(row, "\t"))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if !colors || !stateColorsAllowed() {
		_, err := io.WriteString(out, table.String())
		return err
	}
	// Add ANSI sequences only after calculating column widths. Use the original
	// cell lengths rather than splitting on spaces: names may contain spaces.
	lines := strings.Split(table.String(), "\n")
	for i, row := range rows {
		palette := []string{instanceStateColor("idle"), templateTypeColor(row[1]), "\x1b[90m", ""}
		if i == 0 {
			palette = []string{"\x1b[1m", "\x1b[1m", "\x1b[1m", "\x1b[1m"}
		}
		var line strings.Builder
		rest := lines[i]
		for col, cell := range row {
			padding := len(rest) - len(strings.TrimLeft(rest, " "))
			line.WriteString(rest[:padding])
			rest = rest[padding:]
			if palette[col] != "" {
				line.WriteString(palette[col])
			}
			line.WriteString(rest[:len(cell)])
			if palette[col] != "" {
				line.WriteString("\x1b[0m")
			}
			rest = rest[len(cell):]
		}
		line.WriteString(rest)
		lines[i] = line.String()
	}
	_, err := io.WriteString(out, strings.Join(lines, "\n"))
	return err
}
