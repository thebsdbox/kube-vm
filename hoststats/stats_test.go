package hoststats

import "testing"

func TestClampPercent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input float64
		want  float64
	}{
		{name: "negative", input: -1, want: 0},
		{name: "in range", input: 42.5, want: 42.5},
		{name: "over", input: 140, want: 100},
	} {
		if got := ClampPercent(tc.input); got != tc.want {
			t.Fatalf("%s: ClampPercent(%v) = %v, want %v", tc.name, tc.input, got, tc.want)
		}
	}
}

func TestParseStatusLineUint64(t *testing.T) {
	got, err := ParseStatusLineUint64("VmRSS:\t   15432 kB", "VmRSS:", "kB", 1024)
	if err != nil {
		t.Fatalf("ParseStatusLineUint64 returned error: %v", err)
	}
	if want := uint64(15432 * 1024); got != want {
		t.Fatalf("ParseStatusLineUint64 = %d, want %d", got, want)
	}
}