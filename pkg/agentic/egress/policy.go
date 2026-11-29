package egress

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

const (
	ModeAllowlist = "allowlist"
	ModeOpen      = "open"
	MaxDomains    = 256
)

const maxNameLen = 253

// Policy is the per-VM egress policy.
type Policy struct {
	Mode         string   `json:"mode"`          // "allowlist" (default when empty) or "open"
	Domains      []string `json:"domains"`       // normalized; never nil after NormalizePolicy
	AllowPrivate bool     `json:"allow_private"` // permit upstream connections to RFC1918/CGNAT/ULA addresses
}

// NormalizeDomain lowercases, trims spaces and one trailing dot, and validates
// an allowlist entry. "example.com" matches itself and all subdomains;
// "*.example.com" matches subdomains only.
func NormalizeDomain(s string) (string, error) {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	invalid := func(why string) (string, error) {
		return "", fmt.Errorf("invalid domain %q: %s", s, why)
	}
	switch {
	case d == "":
		return invalid("empty")
	case strings.Contains(d, "/"):
		return invalid("must be a hostname, not a URL")
	case isIPLiteral(d):
		return invalid("IP addresses are not allowed")
	case strings.Contains(d, ":"):
		return invalid("ports are not allowed")
	}
	name, wildcard := strings.CutPrefix(d, "*.")
	if len(name) > maxNameLen {
		return invalid("name too long")
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		if wildcard {
			return invalid("wildcard must cover at least two labels, e.g. *.example.com")
		}
		return invalid("must contain at least one dot")
	}
	for _, l := range labels {
		if !validLabel(l, true) {
			return invalid(fmt.Sprintf("invalid label %q", l))
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return invalid("top-level label must not be numeric")
	}
	return d, nil
}

// NormalizePolicy validates the mode (empty means allowlist) and normalizes,
// de-duplicates and sorts the domains.
func NormalizePolicy(p Policy) (Policy, error) {
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	switch mode {
	case "":
		mode = ModeAllowlist
	case ModeAllowlist, ModeOpen:
	default:
		return Policy{}, fmt.Errorf("invalid egress mode %q (want %q or %q)", p.Mode, ModeAllowlist, ModeOpen)
	}
	domains := make([]string, 0, len(p.Domains))
	for _, raw := range p.Domains {
		d, err := NormalizeDomain(raw)
		if err != nil {
			return Policy{}, err
		}
		domains = append(domains, d)
	}
	slices.Sort(domains)
	domains = slices.Compact(domains)
	if len(domains) > MaxDomains {
		return Policy{}, fmt.Errorf("too many egress domains: %d (max %d)", len(domains), MaxDomains)
	}
	return Policy{Mode: mode, Domains: domains, AllowPrivate: p.AllowPrivate}, nil
}

// Allows reports whether host (any case, optional trailing dot, no port) is
// permitted, along with a short reason.
func (p Policy) Allows(host string) (bool, string) {
	if p.Mode == ModeOpen {
		return true, "open egress"
	}
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "" {
		return false, "missing hostname"
	}
	if !validHostname(h) {
		return false, "invalid hostname"
	}
	for _, d := range p.Domains {
		if matchDomain(d, h) {
			return true, "matches " + d
		}
	}
	return false, "not in allowlist"
}

func matchDomain(entry, host string) bool {
	if suffix, ok := strings.CutPrefix(entry, "*"); ok {
		return len(host) > len(suffix) && strings.HasSuffix(host, suffix)
	}
	if host == entry {
		return true
	}
	n := len(host) - len(entry)
	return n > 0 && host[n-1] == '.' && host[n:] == entry
}

func validHostname(h string) bool {
	if len(h) > maxNameLen {
		return false
	}
	for l := range strings.SplitSeq(h, ".") {
		if !validLabel(l, false) {
			return false
		}
	}
	return true
}

// validLabel accepts lowercase LDH labels plus '_'; strict additionally
// rejects leading and trailing hyphens.
func validLabel(l string, strict bool) bool {
	if len(l) == 0 || len(l) > 63 {
		return false
	}
	if strict && (l[0] == '-' || l[len(l)-1] == '-') {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func isIPLiteral(s string) bool {
	_, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	return err == nil
}
