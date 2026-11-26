package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestAgentSecretSetReadsStdinAndNeverPrintsValue(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	const value = "ghp_fromstdin0123456789"
	var got map[string]any
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action != "agent" {
			t.Fatalf("unexpected action %s", action)
		}
		got = map[string]any{}
		for k, v := range payload {
			got[k] = v
		}
		data, _ := json.Marshal(map[string]any{"secret": map[string]any{"name": "copilot", "env": "COPILOT_GITHUB_TOKEN", "fingerprint": "hmac:abcd", "length": len(value)}})
		return control.Response{OK: true, Data: data}, nil
	}
	cmd := newAgentCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(value + "\n"))
	cmd.SetArgs([]string{"secret", "set", "copilot", "--env", "COPILOT_GITHUB_TOKEN"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got["op"] != "secret.put" || got["value"] != value || got["env"] != "COPILOT_GITHUB_TOKEN" || got["actor"] == "" {
		t.Fatalf("payload = %v", got)
	}
	if strings.Contains(out.String(), value) || !strings.Contains(out.String(), "fingerprint=hmac:abcd") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestResolveDomainsMergesPresetsAndAgentDomains(t *testing.T) {
	var catalog agentCatalog
	if err := json.Unmarshal([]byte(`{"catalog":[{"id":"claude","runtime_domains":["anthropic.com"]}],"presets":{"github":["github.com","githubusercontent.com"]}}`), &catalog); err != nil {
		t.Fatal(err)
	}
	got, err := resolveDomains(catalog, []string{"claude"}, []string{" GitHub.com ", "proxy.golang.org"}, []string{"GitHub"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "anthropic.com,github.com,githubusercontent.com,proxy.golang.org" {
		t.Fatalf("domains = %v", got)
	}
	if got, _ := resolveDomains(catalog, []string{"claude"}, nil, nil, false); len(got) != 0 {
		t.Fatalf("agent domains added with --no-agent-domains: %v", got)
	}
	if _, err := resolveDomains(catalog, nil, nil, []string{"nope"}, true); err == nil {
		t.Fatal("unknown preset accepted")
	}
}
