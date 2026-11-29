package agentic

import (
	_ "embed"
	"slices"
)

// guestHelper is uploaded to /run/kube-vm-agent/kube-vm-agent in every agent VM.
//
//go:embed guest/kube-vm-agent.sh
var guestHelper []byte

// Credential is one environment variable an agent accepts for model access.
// Any one credential of an agent is sufficient.
type Credential struct {
	Env         string `json:"env"`
	Description string `json:"description"`
}

// Agent describes an agent CLI that can be installed and prompted in a VM.
type Agent struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Description      string       `json:"description"`
	Credentials      []Credential `json:"credentials"`
	RuntimeDomains   []string     `json:"runtime_domains"`
	InstallDomains   []string     `json:"install_domains"`
	SupportsContinue bool         `json:"supports_continue"`
	SupportsModel    bool         `json:"supports_model"`
	Service          string       `json:"service,omitempty"`
}

// installDomains are allowed while the helper installs Node.js and the agents'
// npm packages, and git from the Ubuntu, Debian or Alpine package mirrors when
// the image lacks it.
var installDomains = []string{
	"archive.ubuntu.com", "deb.debian.org", "dl-cdn.alpinelinux.org", "nodejs.org",
	"ports.ubuntu.com", "registry.npmjs.org", "security.debian.org", "security.ubuntu.com",
}

var catalog = []Agent{
	{
		ID: "copilot", Name: "GitHub Copilot CLI",
		Description: "Agentic coding with GitHub Copilot models; runs copilot -p non-interactively with all tools, paths and URLs allowed inside the VM.",
		Credentials: []Credential{
			{Env: "COPILOT_GITHUB_TOKEN", Description: "Fine-grained PAT with the Copilot Requests permission"},
			{Env: "GH_TOKEN", Description: "GitHub token (also used for git and gh)"},
			{Env: "GITHUB_TOKEN", Description: "GitHub token"},
		},
		RuntimeDomains:   []string{"api.github.com", "github.com", "githubcopilot.com", "githubusercontent.com"},
		InstallDomains:   installDomains,
		SupportsContinue: true, SupportsModel: true,
	},
	{
		ID: "claude", Name: "Claude Code",
		Description: "Anthropic Claude Code in print mode with permission prompts bypassed inside the sandbox VM.",
		Credentials: []Credential{
			{Env: "ANTHROPIC_API_KEY", Description: "Anthropic API key"},
			{Env: "CLAUDE_CODE_OAUTH_TOKEN", Description: "Claude subscription token from claude setup-token"},
		},
		RuntimeDomains:   []string{"anthropic.com", "claude.ai"},
		InstallDomains:   installDomains,
		SupportsContinue: true, SupportsModel: true,
	},
	{
		ID: "codex", Name: "OpenAI Codex",
		Description: "codex exec with approvals and the inner sandbox delegated to the VM boundary.",
		Credentials: []Credential{
			{Env: "CODEX_API_KEY", Description: "OpenAI API key for codex exec"},
			{Env: "OPENAI_API_KEY", Description: "OpenAI API key"},
		},
		RuntimeDomains:   []string{"chatgpt.com", "openai.com"},
		InstallDomains:   installDomains,
		SupportsContinue: true, SupportsModel: true,
	},
	{
		ID: "gemini", Name: "Gemini CLI",
		Description: "Google Gemini CLI in YOLO mode for unattended runs.",
		Credentials: []Credential{
			{Env: "GEMINI_API_KEY", Description: "Google AI Studio key"},
			{Env: "GOOGLE_API_KEY", Description: "Google Cloud API key"},
		},
		RuntimeDomains:   []string{"googleapis.com"},
		InstallDomains:   installDomains,
		SupportsContinue: false, SupportsModel: true,
	},
	{
		ID: "openclaw", Name: "OpenClaw",
		Description: "Self-hosted personal agent; prompts run with openclaw agent --local and the gateway runs as a loopback-only systemd service.",
		Credentials: []Credential{
			{Env: "ANTHROPIC_API_KEY", Description: "Anthropic model provider key"},
			{Env: "OPENAI_API_KEY", Description: "OpenAI model provider key"},
			{Env: "OPENROUTER_API_KEY", Description: "OpenRouter model provider key"},
			{Env: "GEMINI_API_KEY", Description: "Gemini model provider key"},
		},
		RuntimeDomains:   []string{"anthropic.com", "googleapis.com", "openai.com", "openrouter.ai"},
		InstallDomains:   installDomains,
		SupportsContinue: true,
		Service:          "kube-vm-openclaw-gateway.service",
	},
}

// Presets are convenience allowlist groups offered by the UI and CLI.
var Presets = map[string][]string{
	"GitHub":         {"api.github.com", "codeload.github.com", "github.com", "githubusercontent.com"},
	"Go modules":     {"proxy.golang.org", "storage.googleapis.com", "sum.golang.org"},
	"npm":            {"registry.npmjs.org"},
	"PyPI":           {"files.pythonhosted.org", "pypi.org"},
	"Ubuntu archive": {"archive.ubuntu.com", "ports.ubuntu.com", "security.ubuntu.com"},
}

// Catalog returns a copy of the supported agents.
func Catalog() []Agent {
	out := make([]Agent, len(catalog))
	for i, a := range catalog {
		a.Credentials = slices.Clone(a.Credentials)
		a.RuntimeDomains = slices.Clone(a.RuntimeDomains)
		a.InstallDomains = slices.Clone(a.InstallDomains)
		out[i] = a
	}
	return out
}

func lookupAgent(id string) (Agent, bool) {
	for _, a := range catalog {
		if a.ID == id {
			return a, true
		}
	}
	return Agent{}, false
}

func domainsFor(agents []string, install bool) []string {
	var out []string
	for _, id := range agents {
		if a, ok := lookupAgent(id); ok {
			if install {
				out = append(out, a.InstallDomains...)
			} else {
				out = append(out, a.RuntimeDomains...)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
