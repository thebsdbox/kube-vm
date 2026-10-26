package control

import (
	"encoding/json"
	"testing"
)

func TestParseIOUringOptions(t *testing.T) {
	for _, tt := range []struct {
		name    string
		payload string
		enabled bool
		depth   int
		wantErr bool
	}{
		{"default", `{}`, false, 32, false},
		{"disabled ignores depth", `{"io_uring_queue_depth":-1}`, false, 32, false},
		{"enabled default", `{"io_uring_block":true}`, true, 32, false},
		{"zero default", `{"io_uring_block":true,"io_uring_queue_depth":0}`, true, 32, false},
		{"minimum", `{"io_uring_block":true,"io_uring_queue_depth":1}`, true, 1, false},
		{"maximum", `{"io_uring_block":true,"io_uring_queue_depth":256}`, true, 256, false},
		{"negative", `{"io_uring_block":true,"io_uring_queue_depth":-1}`, false, 0, true},
		{"excess", `{"io_uring_block":true,"io_uring_queue_depth":257}`, false, 0, true},
		{"fraction", `{"io_uring_block":true,"io_uring_queue_depth":1.5}`, false, 0, true},
		{"wrong depth type", `{"io_uring_block":true,"io_uring_queue_depth":"32"}`, false, 0, true},
		{"wrong boolean type", `{"io_uring_block":"true"}`, false, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var payload map[string]any
			if err := json.Unmarshal([]byte(tt.payload), &payload); err != nil {
				t.Fatal(err)
			}
			enabled, depth, err := ParseIOUringOptions(payload)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v", err)
			}
			if err == nil && (enabled != tt.enabled || depth != tt.depth) {
				t.Fatalf("got (%v, %d), want (%v, %d)", enabled, depth, tt.enabled, tt.depth)
			}
		})
	}
}
