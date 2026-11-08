package main

import (
	"os"
	"strings"
	"testing"
)

func TestInstanceStatesMatchWebColors(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	if _, set := os.LookupEnv("NO_COLOR"); set {
		t.Skip("NO_COLOR disables terminal colours")
	}
	plain := "UID     STATE    IP\nvm-a    running  -\nvm-b    idle     -\nvm-c    paused   -\nvm-d    stopped  -\nvm-e    unknown  -\n"
	colored := colorInstanceStates(plain, true)
	for state, color := range map[string]string{
		"running": "\x1b[38;2;71;217;166m",
		"idle": "\x1b[38;2;156;219;255m",
		"paused": "\x1b[38;2;255;213;128m",
		"stopped": "\x1b[38;2;241;132;132m",
	} {
		if !strings.Contains(colored, color+state+"\x1b[0m") {
			t.Errorf("%s does not use the web UI colour", state)
		}
		colored = strings.ReplaceAll(colored, color, "")
	}
	colored = strings.ReplaceAll(colored, "\x1b[0m", "")
	if colored != plain { t.Fatal("state colours changed table alignment or text") }
	if got := colorInstanceStates(plain, false); got != plain { t.Fatal("plain output was coloured") }
}

func TestInstanceStatesRespectNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	table := "UID STATE\nvm running\n"
	if got := colorInstanceStates(table, true); got != table { t.Fatal("NO_COLOR was ignored") }
}