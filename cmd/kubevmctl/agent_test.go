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

func TestAgentModelsListsAndPromptWarnsOnUnlistedModel(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	var ops []map[string]any
	controlDial = func(_ string, _ string, payload map[string]any) (control.Response, error) {
		ops = append(ops, payload)
		var data any
		switch payload["op"] {
		case "session.get":
			data = map[string]any{"session": map[string]any{"id": "s1", "agents": []string{"copilot"}}}
		case "models.list":
			data = map[string]any{"agent": "copilot", "models": []map[string]any{{"id": "gpt-6.1-sol", "name": "GPT-6.1", "sources": []string{"agent", "provider"}}},
				"sources": []map[string]any{{"kind": "agent", "name": "copilot", "ok": true, "count": 1}, {"kind": "provider", "name": "github-copilot", "detail": "no github-copilot key is injected"}}}
		case "prompt.submit":
			data = map[string]any{"interaction": map[string]any{"id": "p1"}, "session": "s1"}
		}
		raw, _ := json.Marshal(data)
		return control.Response{OK: true, Data: raw}, nil
	}
	run := func(args ...string) (string, string) {
		cmd := newAgentCmd()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String(), errOut.String()
	}

	out, errOut := run("models", "dev", "--refresh")
	if !strings.Contains(out, "gpt-6.1-sol") || !strings.Contains(out, "agent,provider") || !strings.Contains(errOut, "provider github-copilot: unavailable: no github-copilot key") {
		t.Fatalf("models output = %q / %q", out, errOut)
	}
	if last := ops[len(ops)-1]; last["op"] != "models.list" || last["agent"] != "copilot" || last["refresh"] != true {
		t.Fatalf("models payload = %v", last)
	}

	_, errOut = run("prompt", "dev", "--detach", "--model", "gpt-6.1-typo", "hello")
	if !strings.Contains(errOut, `warning: model "gpt-6.1-typo" is not among the 1 models listed for copilot`) {
		t.Fatalf("no warning for an unlisted model: %q", errOut)
	}
	if last := ops[len(ops)-1]; last["op"] != "prompt.submit" || last["model"] != "gpt-6.1-typo" {
		t.Fatalf("prompt not sent after warning: %v", last)
	}
	if _, errOut = run("prompt", "dev", "--detach", "--model", "gpt-6.1-sol", "hello"); strings.Contains(errOut, "warning") {
		t.Fatalf("warned about a listed model: %q", errOut)
	}
}
