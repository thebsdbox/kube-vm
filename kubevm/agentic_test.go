package kubevm

import (
	"strings"
	"testing"
)

func TestParseEgressPolicy(t *testing.T) {
	if p, err := parseEgressPolicy(map[string]any{}); p != nil || err != nil {
		t.Fatalf("absent policy = %v, %v", p, err)
	}
	p, err := parseEgressPolicy(map[string]any{"egress": map[string]any{"domains": []any{" GitHub.com. ", "*.githubusercontent.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != "allowlist" || strings.Join(p.Domains, ",") != "*.githubusercontent.com,github.com" {
		t.Fatalf("policy = %+v", p)
	}
	for _, bad := range []any{"github.com", map[string]any{"mode": "deny"}, map[string]any{"domains": []any{"https://x"}}, map[string]any{"allow": true}} {
		if _, err := parseEgressPolicy(map[string]any{"egress": bad}); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestStartEgressRequiresSingleNATInterface(t *testing.T) {
	p, err := parseEgressPolicy(map[string]any{"egress": map[string]any{"domains": []any{"github.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	c := &vmController{uid: "agent-demo"}
	if err := c.startEgress(*p, nil); err == nil || !strings.Contains(err.Error(), "NAT") {
		t.Fatalf("err = %v", err)
	}
	if c.egress != nil {
		t.Fatal("filter attached without a NAT interface")
	}
}
