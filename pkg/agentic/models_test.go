package agentic

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// Trimmed from the real CLI output of each agent.
const (
	copilotHelpConfig = "  `logLevel`: log level\n    - For one run, pass --log-level\n\n" +
		"  `model`: AI model to use for Copilot CLI, including custom and local models; can be changed with /model command or --model flag option.\n" +
		"    - \"claude-sonnet-5.5\"\n    - \"gpt-6.1-sol\"\n    - \"gemini-3.8-flash\"\n\n" +
		"  `contextTier`: context window tier for tiered-pricing models (e.g., \"default\" or \"long_context\").\n" +
		"    - When unset, a model starts on the tier its catalog entry prefers, else \"default\"\n"
	claudeHelp = "  --mcp-config <configs...>             Load MCP servers from JSON files or\n" +
		"                                        strings (space-separated)\n" +
		"  --model <model>                       Model for the current session. Use an\n" +
		"                                        alias for the latest model (e.g.\n" +
		"                                        'fable', 'opus', or 'sonnet') or a\n" +
		"                                        model's full name.\n" +
		"  -n, --name <name>                     Set a display name for this session\n" +
		"                                        ('ignored' is not a model)\n"
	codexModels = `{"models":[{"slug":"gpt-6.1-codex","display_name":"GPT-6.1 Codex","description":"Coding model","visibility":"list","base_instructions":"..."},` +
		`{"slug":"internal-eval","display_name":"Hidden","visibility":"hide"},{"slug":"gpt-6.1-mini","display_name":"gpt-6.1-mini","visibility":"list"}]}`
	geminiModels = "Loaded cached credentials.\n" + `[{"modelId":"auto","id":"auto","displayName":"Auto","description":"Let Gemini CLI decide"},` +
		`{"id":"gemini-4-pro","displayName":"Gemini 4 Pro","description":"\u001b[1mBest\u001b[0m quality"}]`
)

func record(kind string, fields ...string) string {
	last := len(fields) - 1
	fields[last] = base64.StdEncoding.EncodeToString([]byte(fields[last]))
	return kind + " " + strings.Join(fields, " ") + "\n"
}

func ids(models []Model) []string {
	var out []string
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

func TestParseAgentModels(t *testing.T) {
	for _, tc := range []struct {
		agent, out string
		want       []string
	}{
		{"copilot", copilotHelpConfig, []string{"claude-sonnet-5.5", "gpt-6.1-sol", "gemini-3.8-flash"}},
		{"claude", claudeHelp, []string{"fable", "opus", "sonnet"}},
		{"claude", "Usage: claude [options]\n", claudeAliases},
		{"codex", "WARNING: proceeding\n" + codexModels, []string{"gpt-6.1-codex", "gpt-6.1-mini"}},
		{"gemini", geminiModels, []string{"auto", "gemini-4-pro"}},
		{"gemini", "not json", nil},
	} {
		if got := ids(parseAgentModels(tc.agent, tc.out)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: models = %v, want %v", tc.agent, got, tc.want)
		}
	}
}

func TestParseProviderModels(t *testing.T) {
	for _, tc := range []struct {
		provider, body string
		want           []string
	}{
		{"github-copilot", `{"data":[{"id":"gpt-6.1-sol","name":"GPT-6.1","capabilities":{"type":"chat"}},` +
			`{"id":"text-embedding-3","capabilities":{"type":"embeddings"}},{"id":"old","model_picker_enabled":false},` +
			`{"id":"blocked","policy":{"state":"disabled"}},{"id":"claude-fable-5.2","model_picker_enabled":true}]}`,
			[]string{"gpt-6.1-sol", "claude-fable-5.2"}},
		{"anthropic", `{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5"}],"has_more":false}`, []string{"claude-opus-5-5"}},
		{"openai", `{"data":[{"id":"whisper-1"},{"id":"gpt-6.1-codex"},{"id":"gpt-6-realtime"},{"id":"o5-mini"},{"id":"text-embedding-3-large"},{"id":"codex-mini"},{"id":"omni-moderation"}]}`,
			[]string{"codex-mini", "gpt-6.1-codex", "o5-mini"}},
		{"gemini", `{"models":[{"name":"models/gemini-4-pro","supportedGenerationMethods":["generateContent","countTokens"]},` +
			`{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]},{"name":"models/imagen-4","supportedGenerationMethods":["predict"]}]}`,
			[]string{"gemini-4-pro"}},
	} {
		models, err := parseProviderModels(tc.provider, []byte(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.provider, err)
		}
		if got := ids(models); !slices.Equal(got, tc.want) {
			t.Errorf("%s: models = %v, want %v", tc.provider, got, tc.want)
		}
	}
	if _, err := parseProviderModels("openai", []byte("<html>")); err == nil {
		t.Fatal("non-JSON provider response accepted")
	}
}

func TestParseModelsMergesSourcesAndReportsFailures(t *testing.T) {
	copilot, _ := lookupAgent("copilot")
	red := NewRedactor(map[string][]byte{"copilot": []byte(testToken)})
	raw := "==> noise\n" +
		record("cli", "0", copilotHelpConfig) +
		record("api", "github-copilot", "200", `{"data":[{"id":"gpt-6.1-sol","name":"GPT-6.1 `+testToken+`"},{"id":"o5-preview","name":"o5\u0007 preview"},{"id":"bad id; rm -rf /"}]}`)
	list := parseModels(copilot, raw, red)
	if got := ids(list.Models); !slices.Equal(got, []string{"claude-sonnet-5.5", "gpt-6.1-sol", "gemini-3.8-flash", "o5-preview"}) {
		t.Fatalf("merged models = %v", got)
	}
	sol := list.Models[1]
	if !slices.Equal(sol.Sources, []string{modelSourceAgent, modelSourceVendor}) || strings.Contains(sol.Name, testToken) || !strings.Contains(sol.Name, "[REDACTED") {
		t.Fatalf("shared model = %+v", sol)
	}
	if list.Models[3].Name != "o5 preview" {
		t.Fatalf("control characters kept: %q", list.Models[3].Name)
	}
	if len(list.Sources) != 2 || !list.Sources[0].OK || list.Sources[0].Count != 3 || !list.Sources[1].OK || list.Sources[1].Count != 2 {
		t.Fatalf("sources = %+v", list.Sources)
	}

	for _, tc := range []struct {
		line, detail string
	}{
		{"api github-copilot nokey\n", "no github-copilot key is injected"},
		{"api github-copilot badkey\n", "unexpected characters"},
		{record("api", "github-copilot", "curl-6", "curl: (6) Could not resolve host: api.githubcopilot.com\n"), "egress policy allows api.githubcopilot.com"},
		{record("api", "github-copilot", "401", `{"error":{"message":"bad token `+testToken+`"}}`), "rejected the key (HTTP 401): bad token [REDACTED"},
		{record("api", "github-copilot", "500", "upstream down"), "HTTP 500: upstream down"},
		{record("api", "github-copilot", "200", "<html>"), "unexpected response"},
		{record("cli", "127", "bash: copilot: command not found"), "could not list models (status 127): bash: copilot: command not found"},
	} {
		list := parseModels(copilot, tc.line, red)
		if len(list.Sources) != 1 || list.Sources[0].OK || !strings.Contains(list.Sources[0].Detail, tc.detail) {
			t.Errorf("%q: sources = %+v, want detail %q", tc.line, list.Sources, tc.detail)
		}
		if strings.Contains(list.Sources[0].Detail, testToken) {
			t.Errorf("%q: key in detail", tc.line)
		}
	}
}

func TestModelCacheExpiresAndForgets(t *testing.T) {
	r := &runtime{}
	now := time.Now()
	gen := r.modelGeneration()
	r.storeModels("copilot", gen, ModelList{Agent: "copilot", Models: []Model{{ID: "a", Sources: []string{"agent"}}}, FetchedAt: now})
	got, ok := r.cachedModels("copilot", now.Add(time.Minute))
	if !ok || !got.Cached || !got.Has("a") {
		t.Fatalf("cache miss: %+v %v", got, ok)
	}
	got.Models[0].Sources[0] = "mutated"
	if again, _ := r.cachedModels("copilot", now); again.Models[0].Sources[0] != "agent" {
		t.Fatal("cached list shares memory with callers")
	}
	if _, ok := r.cachedModels("copilot", now.Add(modelCacheTTL)); ok {
		t.Fatal("expired list returned")
	}
	r.forgetModels()
	if _, ok := r.cachedModels("copilot", now); ok {
		t.Fatal("list survived forgetModels")
	}
	// A fetch that started before the keys changed must not be cached.
	r.storeModels("copilot", gen, ModelList{FetchedAt: now})
	if _, ok := r.cachedModels("copilot", now); ok {
		t.Fatal("stale fetch cached")
	}
}

func TestManagerListsModels(t *testing.T) {
	h := newHarness(t)
	h.guest.models = record("cli", "0", copilotHelpConfig) +
		record("api", "github-copilot", "200", `{"data":[{"id":"gpt-6.1-sol"},{"id":"o5-preview","name":"echo `+testToken+`"}]}`)
	h.guest.staleHelper = true
	s := h.create(t, "")
	if s.State != StateReady {
		t.Fatalf("session = %s: %s", s.State, s.Error)
	}
	countModels := func() (n int) {
		h.guest.mu.Lock()
		defer h.guest.mu.Unlock()
		for _, c := range h.guest.commands {
			if strings.Contains(c, "'models'") {
				n++
			}
		}
		return n
	}
	list, err := h.m.Models("web:test", s.ID, "copilot", false)
	if err != nil {
		t.Fatal(err)
	}
	if list.Cached || !list.Has("claude-sonnet-5.5") || !list.Has("o5-preview") || len(list.Models) != 4 {
		t.Fatalf("list = %+v", list)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), testToken) {
		t.Fatal("injected key in model list")
	}
	// The stale helper was replaced and the command retried.
	if n := countModels(); n != 2 {
		t.Fatalf("models ran %d times, want 2", n)
	}

	cached, err := h.m.Models("web:test", s.ID, "copilot", false)
	if err != nil || !cached.Cached || countModels() != 2 {
		t.Fatalf("second listing cached=%v runs=%d err=%v", cached.Cached, countModels(), err)
	}
	if fresh, err := h.m.Models("web:test", s.ID, "copilot", true); err != nil || fresh.Cached || countModels() != 3 {
		t.Fatalf("refresh cached=%v runs=%d err=%v", fresh.Cached, countModels(), err)
	}
	if _, err := h.m.Inject("web:test", s.ID); err != nil {
		t.Fatal(err)
	}
	if after, err := h.m.Models("web:test", s.ID, "copilot", false); err != nil || after.Cached {
		t.Fatalf("listing after re-injection cached=%v err=%v", after.Cached, err)
	}

	listed := 0
	for _, e := range h.m.Audit(s.ID, 0) {
		if e.Type == "models.listed" {
			listed++
			if e.Data["agent"] != "copilot" || e.Actor != "web:test" {
				t.Fatalf("audit event = %+v", e)
			}
		}
	}
	if listed != 3 {
		t.Fatalf("models.listed events = %d, want 3 (cache hits are not audited)", listed)
	}

	for _, tc := range []struct{ agent, want string }{
		{"openclaw", "does not accept a model override"},
		{"claude", "not installed in this session"},
		{"nope", "unknown agent"},
	} {
		if _, err := h.m.Models("web:test", s.ID, tc.agent, false); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.agent, err, tc.want)
		}
	}
	if _, err := h.m.Dispatch("cli:test", "models.list", map[string]any{"session": "demo", "agent": "copilot"}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
}
