package egress

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalizeDomain(t *testing.T) {
	valid := map[string]string{
		"github.com":                            "github.com",
		"  GitHub.COM. ":                        "github.com",
		"*.github.com":                          "*.github.com",
		"_acme-challenge.example.com":           "_acme-challenge.example.com",
		"a-b.example.co.uk":                     "a-b.example.co.uk",
		"x." + strings.Repeat("a", 63) + ".com": "x." + strings.Repeat("a", 63) + ".com",
	}
	for in, want := range valid {
		got, err := NormalizeDomain(in)
		if err != nil || got != want {
			t.Errorf("NormalizeDomain(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	invalid := []string{
		"", " ", ".", "*", "*.", "*.com", "localhost", "com",
		"1.2.3.4", "::1", "[::1]", "github.com:443", "https://github.com", "github.com/path",
		"-bad.example.com", "bad-.example.com", "a..example.com", "github.com..",
		"a.*.example.com", "**.example.com", "exa mple.com", "ex!ample.com", "example.123",
		strings.Repeat("a", 64) + ".com",
		strings.Repeat(strings.Repeat("a", 60)+".", 5) + "com",
	}
	for _, in := range invalid {
		if got, err := NormalizeDomain(in); err == nil {
			t.Errorf("NormalizeDomain(%q) = %q, want error", in, got)
		}
	}
}

func TestNormalizePolicy(t *testing.T) {
	p, err := NormalizePolicy(Policy{Domains: []string{"b.example.com", "A.example.com", "b.example.com.", "*.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != ModeAllowlist {
		t.Errorf("mode = %q, want %q", p.Mode, ModeAllowlist)
	}
	if want := []string{"*.example.com", "a.example.com", "b.example.com"}; !slices.Equal(p.Domains, want) {
		t.Errorf("domains = %q, want %q", p.Domains, want)
	}

	p, err = NormalizePolicy(Policy{Mode: " Open ", AllowPrivate: true})
	if err != nil || p.Mode != ModeOpen || p.Domains == nil || len(p.Domains) != 0 || !p.AllowPrivate {
		t.Errorf("open policy = %+v, %v", p, err)
	}

	if _, err := NormalizePolicy(Policy{Mode: "deny"}); err == nil {
		t.Error("invalid mode accepted")
	}
	if _, err := NormalizePolicy(Policy{Domains: []string{"ok.com", "bad"}}); err == nil {
		t.Error("invalid domain accepted")
	}
	many := make([]string, MaxDomains+1)
	for i := range many {
		many[i] = strings.Repeat("a", i%60+1) + ".example" + strings.Repeat("x", i/60) + ".com"
	}
	if _, err := NormalizePolicy(Policy{Domains: many}); err == nil {
		t.Error("too many domains accepted")
	}
	if _, err := NormalizePolicy(Policy{Domains: append(many[:MaxDomains], many[0])}); err != nil {
		t.Errorf("MaxDomains after dedupe rejected: %v", err)
	}
}

func TestPolicyAllows(t *testing.T) {
	p, err := NormalizePolicy(Policy{Domains: []string{"github.com", "*.githubusercontent.com"}})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		host   string
		ok     bool
		reason string
	}{
		{"github.com", true, "matches github.com"},
		{"api.github.com", true, "matches github.com"},
		{"API.GitHub.com.", true, "matches github.com"},
		{"notgithub.com", false, "not in allowlist"},
		{"github.com.evil.org", false, "not in allowlist"},
		{"raw.githubusercontent.com", true, "matches *.githubusercontent.com"},
		{"githubusercontent.com", false, "not in allowlist"},
		{"github.com:443", false, "invalid hostname"},
		{"evil.org/.github.com", false, "invalid hostname"},
		{"", false, "missing hostname"},
	}
	for _, tt := range tests {
		ok, reason := p.Allows(tt.host)
		if ok != tt.ok || reason != tt.reason {
			t.Errorf("Allows(%q) = %v, %q; want %v, %q", tt.host, ok, reason, tt.ok, tt.reason)
		}
	}
	if ok, reason := (Policy{Mode: ModeOpen}).Allows("anything.example"); !ok || reason != "open egress" {
		t.Errorf("open Allows = %v, %q", ok, reason)
	}
}
