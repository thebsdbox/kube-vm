package control

import (
	"math"
	"testing"
)

func TestParseMemoryOptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		enabled bool
		minimum int
		invalid bool
	}{
		{"default", nil, false, 0, false},
		{"disabled", map[string]any{"memory_balancing": false}, false, 0, false},
		{"half", map[string]any{"memory_balancing": true, "mem": 2048}, true, 1024, false},
		{"default RAM", map[string]any{"memory_balancing": true}, true, 512, false},
		{"small RAM", map[string]any{"memory_balancing": true, "mem": 1}, true, 1, false},
		{"saved RAM", map[string]any{"memory_balancing": true, "mem": "1024"}, true, 512, false},
		{"explicit", map[string]any{"memory_balancing": true, "memory_min": float64(1024)}, true, 1024, false},
		{"min alone", map[string]any{"memory_min": 64}, false, 0, true},
		{"disabled min", map[string]any{"memory_balancing": false, "memory_min": 64}, false, 0, true},
		{"bad bool", map[string]any{"memory_balancing": "true"}, false, 0, true},
		{"null bool", map[string]any{"memory_balancing": nil}, false, 0, true},
		{"zero", map[string]any{"memory_balancing": true, "memory_min": 0}, false, 0, true},
		{"negative", map[string]any{"memory_balancing": true, "memory_min": -1}, false, 0, true},
		{"too large", map[string]any{"memory_balancing": true, "memory_min": 1025}, false, 0, true},
		{"fraction", map[string]any{"memory_balancing": true, "memory_min": 1.5}, false, 0, true},
		{"string", map[string]any{"memory_balancing": true, "memory_min": "64"}, false, 0, true},
		{"null", map[string]any{"memory_balancing": true, "memory_min": nil}, false, 0, true},
		{"bad mem", map[string]any{"memory_balancing": true, "mem": 0}, false, 0, true},
		{"overflow", map[string]any{"memory_balancing": true, "mem": float64(math.MaxInt)}, false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enabled, minimum, err := ParseMemoryOptions(tc.payload)
			if (err != nil) != tc.invalid || (err == nil && (enabled != tc.enabled || minimum != tc.minimum)) {
				t.Fatalf("got (%v, %d, %v)", enabled, minimum, err)
			}
		})
	}
}

func TestParseNestedVirtualization(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    bool
		invalid bool
	}{
		{name: "default"},
		{name: "enabled", payload: map[string]any{"nested_virtualization": true}, want: true},
		{name: "disabled", payload: map[string]any{"nested_virtualization": false}},
		{name: "string", payload: map[string]any{"nested_virtualization": "true"}, invalid: true},
		{name: "null", payload: map[string]any{"nested_virtualization": nil}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseNestedVirtualization(tc.payload)
			if (err != nil) != tc.invalid || (err == nil && got != tc.want) {
				t.Fatalf("got (%t, %v)", got, err)
			}
		})
	}
}
