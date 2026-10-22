package vmconfig

import (
	"net/url"
	"testing"
)

func TestMergeBlockSpecsPreservesEqualsInLocalOverlay(t *testing.T) {
	for _, base := range []string{"/base", "file:/base"} {
		specs, err := MergeBlockSpecs(nil, []string{base + "=/overlay=part"})
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(specs[0])
		if err != nil || parsed.Query().Get("overlay") != "/overlay=part" {
			t.Fatalf("local overlay filename changed: %v %v", specs, err)
		}
		if localBlockPath(parsed) != base {
			t.Fatalf("base changed: got %q, want %q", localBlockPath(parsed), base)
		}
	}
}
