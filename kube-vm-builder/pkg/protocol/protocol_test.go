package protocol

import (
	"strings"
	"testing"
)

func TestArtifactNamesAndLongSidecars(t *testing.T) {
	for _, name := range []string{"../x", "/etc/passwd", ".", "two words", "a/b", "x\n", "é"} {
		if ValidName(name) {
			t.Errorf("accepted %q", name)
		}
	}
	long := strings.Repeat("a", 96)
	for _, suffix := range []string{"", ".manifest", ".sig"} {
		base, valid := ArtifactBase(long + suffix)
		if !valid || base != long {
			t.Errorf("valid long artifact rejected: %q", suffix)
		}
	}
	for _, name := range []string{"x.sig.manifest", "x.manifest.sig", "../x.sig"} {
		if _, valid := ArtifactBase(name); valid {
			t.Errorf("invalid download name accepted: %q", name)
		}
	}
}
