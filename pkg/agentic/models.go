package agentic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Model listing asks the guest helper for two kinds of list: the models the
// installed agent CLI knows about (offline) and the models the provider API
// offers to the injected key (online). Either may be unavailable, so each
// source reports its own status and the merged list is a set of suggestions,
// not an allowlist: prompts may still name any model.

const (
	modelCacheTTL     = 10 * time.Minute
	maxModels         = 500
	maxModelText      = 200
	maxModelsOutput   = 32 << 20
	modelSourceAgent  = "agent"
	modelSourceVendor = "provider"
)

// Model is one model an agent can be prompted with.
type Model struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Sources lists where the model was reported: "agent" (the installed
	// CLI) and/or "provider" (the provider API, for the injected key).
	Sources []string `json:"sources"`
}

// ModelSource is the outcome of one model listing.
type ModelSource struct {
	Kind   string `json:"kind"` // "agent" or "provider"
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Count  int    `json:"count"`
	Detail string `json:"detail,omitempty"`
}

// ModelList is the merged model list for one agent in a session.
type ModelList struct {
	Agent     string        `json:"agent"`
	Models    []Model       `json:"models"`
	Sources   []ModelSource `json:"sources"`
	FetchedAt time.Time     `json:"fetched_at"`
	Cached    bool          `json:"cached"`
}

func (l ModelList) clone() ModelList {
	l.Models = slices.Clone(l.Models)
	for i := range l.Models {
		l.Models[i].Sources = slices.Clone(l.Models[i].Sources)
	}
	l.Sources = slices.Clone(l.Sources)
	return l
}

// Has reports whether id is in the list.
func (l ModelList) Has(id string) bool {
	return slices.ContainsFunc(l.Models, func(m Model) bool { return m.ID == id })
}

func (r *runtime) cachedModels(agent string, now time.Time) (ModelList, bool) {
	r.modelsMu.Lock()
	defer r.modelsMu.Unlock()
	list, ok := r.models[agent]
	if !ok || now.Sub(list.FetchedAt) >= modelCacheTTL {
		return ModelList{}, false
	}
	list = list.clone()
	list.Cached = true
	return list, true
}

// storeModels caches list unless the keys changed since gen was read.
func (r *runtime) storeModels(agent string, gen uint64, list ModelList) {
	r.modelsMu.Lock()
	defer r.modelsMu.Unlock()
	if r.modelsGen != gen {
		return
	}
	if r.models == nil {
		r.models = map[string]ModelList{}
	}
	r.models[agent] = list.clone()
}

func (r *runtime) modelGeneration() uint64 {
	r.modelsMu.Lock()
	defer r.modelsMu.Unlock()
	return r.modelsGen
}

// forgetModels drops cached lists; provider lists depend on the keys.
func (r *runtime) forgetModels() {
	r.modelsMu.Lock()
	defer r.modelsMu.Unlock()
	r.models = nil
	r.modelsGen++
}

// Models lists the models agentID can be prompted with in a ready session.
// Lists are cached per agent for ten minutes; refresh bypasses the cache.
func (m *Manager) Models(actor, sessionID, agentID string, refresh bool) (ModelList, error) {
	agent, ok := lookupAgent(agentID)
	if !ok {
		return ModelList{}, fmt.Errorf("unknown agent %q", agentID)
	}
	if !agent.SupportsModel {
		return ModelList{}, fmt.Errorf("%s does not accept a model override", agent.Name)
	}
	m.mu.Lock()
	s, r, err := m.lookup(sessionID)
	if err == nil && s.State != StateReady {
		err = fmt.Errorf("agent session is %s; models can be listed once it is ready", s.State)
	}
	if err == nil && !containsString(s.Agents, agentID) {
		err = fmt.Errorf("%s is not installed in this session", agent.Name)
	}
	var session Session
	if err == nil {
		session = *s
	}
	m.mu.Unlock()
	if err != nil {
		return ModelList{}, err
	}
	if !refresh {
		if list, ok := r.cachedModels(agentID, m.now()); ok {
			return list, nil
		}
	}
	gen := r.modelGeneration()
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	raw, err := m.fetchModels(ctx, sessionID, &session, agentID)
	if err != nil {
		return ModelList{}, err
	}
	list := parseModels(agent, raw, r.redactor())
	list.FetchedAt = m.now()
	r.storeModels(agentID, gen, list)
	sources := make([]map[string]any, 0, len(list.Sources))
	for _, src := range list.Sources {
		entry := map[string]any{"kind": src.Kind, "name": src.Name, "ok": src.OK, "count": src.Count}
		if src.Detail != "" {
			entry["detail"] = src.Detail
		}
		sources = append(sources, entry)
	}
	m.record(sessionID, actor, "models.listed", map[string]any{
		"agent": agentID, "models": len(list.Models), "refresh": refresh, "sources": sources,
	})
	return list, nil
}

// fetchModels runs the helper's models command. Sessions provisioned by an
// older daemon have a helper without it, so the helper is re-uploaded once.
func (m *Manager) fetchModels(ctx context.Context, id string, s *Session, agent string) (string, error) {
	for attempt := 0; ; attempt++ {
		out := &cappedBuffer{max: maxModelsOutput}
		code, err := m.run(ctx, id, helperCommand(s, false, "models", agent), nil, out)
		if err != nil {
			return "", fmt.Errorf("list models: %w", err)
		}
		text := out.buf.String()
		if code == 0 {
			return text, nil
		}
		if attempt == 0 && strings.Contains(text, "usage: kube-vm-agent") {
			if err := m.uploadHelper(ctx, id, s); err != nil {
				return "", fmt.Errorf("update the guest helper: %w", err)
			}
			continue
		}
		msg := fmt.Sprintf("list models exited with status %d", code)
		if reason := helperError(text); reason != "" {
			msg += ": " + reason
		}
		return "", fmt.Errorf("%s", msg)
	}
}

func (m *Manager) uploadHelper(ctx context.Context, id string, s *Session) error {
	code, err := m.run(ctx, id, s.privileged()+"sh -c "+shellQuote(bootstrapScript), strings.NewReader(string(guestHelper)), io.Discard)
	if err == nil && code != 0 {
		err = fmt.Errorf("exited with status %d", code)
	}
	return err
}

// cappedBuffer keeps the first max bytes written and discards the rest, so
// a misbehaving guest cannot exhaust host memory.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// providerHosts names the API host each provider listing contacts, for hints
// when the request cannot reach it.
var providerHosts = map[string]string{
	"github-copilot": "api.githubcopilot.com",
	"anthropic":      "api.anthropic.com",
	"openai":         "api.openai.com",
	"gemini":         "generativelanguage.googleapis.com",
}

// parseModels turns helper output into a merged, filtered, redacted list.
// Models the agent CLI lists come first, in its order; models only the
// provider reports follow.
func parseModels(agent Agent, raw string, red *Redactor) ModelList {
	list := ModelList{Agent: agent.ID, Models: []Model{}, Sources: []ModelSource{}}
	index := map[string]int{}
	add := func(source string, models []Model) int {
		n := 0
		for _, model := range models {
			if !modelPattern.MatchString(model.ID) {
				continue
			}
			n++
			model.Name, model.Description = cleanModelText(model.Name, red), cleanModelText(model.Description, red)
			if model.Name == model.ID {
				model.Name = ""
			}
			if i, ok := index[model.ID]; ok {
				existing := &list.Models[i]
				if !slices.Contains(existing.Sources, source) {
					existing.Sources = append(existing.Sources, source)
				}
				if existing.Name == "" {
					existing.Name = model.Name
				}
				if existing.Description == "" {
					existing.Description = model.Description
				}
				continue
			}
			if len(list.Models) >= maxModels {
				continue
			}
			model.Sources = []string{source}
			index[model.ID] = len(list.Models)
			list.Models = append(list.Models, model)
		}
		return n
	}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 2 && fields[0] == "cli":
			body := red.String(decodeField(fields, 2))
			src := ModelSource{Kind: modelSourceAgent, Name: agent.ID}
			if fields[1] != "0" {
				src.Detail = fmt.Sprintf("%s could not list models (status %s)%s", agent.Name, fields[1], lastLine(body))
			} else {
				src.OK = true
				src.Count = add(modelSourceAgent, parseAgentModels(agent.ID, body))
				if src.Count == 0 {
					src.Detail = agent.Name + " did not list any models"
				}
			}
			list.Sources = append(list.Sources, src)
		case len(fields) >= 3 && fields[0] == "api":
			provider, status := fields[1], fields[2]
			body := red.String(decodeField(fields, 3))
			src := ModelSource{Kind: modelSourceVendor, Name: provider}
			switch {
			case status == "nokey":
				src.Detail = "no " + provider + " key is injected"
			case status == "badkey":
				src.Detail = "the injected key has unexpected characters, so it was not sent"
			case status == "nocurl":
				src.Detail = "curl is not installed in the guest"
			case strings.HasPrefix(status, "curl-"):
				src.Detail = "request failed" + lastLine(body)
				if host := providerHosts[provider]; host != "" && slices.Contains([]string{"curl-6", "curl-7", "curl-28", "curl-35"}, status) {
					src.Detail += " (check that the egress policy allows " + host + ")"
				}
			case status == "200":
				models, err := parseProviderModels(provider, []byte(body))
				if err != nil {
					src.Detail = "unexpected response: " + err.Error()
					break
				}
				src.OK = true
				src.Count = add(modelSourceVendor, models)
			case status == "401" || status == "403":
				src.Detail = "the provider rejected the key (HTTP " + status + ")" + providerMessage(body)
			default:
				src.Detail = "HTTP " + status + providerMessage(body)
			}
			src.Detail = cleanModelText(src.Detail, red)
			list.Sources = append(list.Sources, src)
		}
	}
	return list
}

func decodeField(fields []string, i int) string {
	if len(fields) <= i {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(fields[i])
	if err != nil {
		return ""
	}
	return string(raw)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if line := strings.TrimSpace(lines[len(lines)-1]); line != "" {
		return ": " + line
	}
	return ""
}

// providerMessage extracts a provider's error message from a JSON body.
func providerMessage(body string) string {
	var v struct {
		Message string `json:"message"`
		Error   any    `json:"error"`
	}
	msg := ""
	if json.Unmarshal([]byte(body), &v) == nil {
		switch e := v.Error.(type) {
		case string:
			msg = e
		case map[string]any:
			msg, _ = e["message"].(string)
		}
		if msg == "" {
			msg = v.Message
		}
	} else {
		msg = strings.TrimSpace(body)
	}
	if msg == "" {
		return ""
	}
	return ": " + msg
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// cleanModelText makes guest-supplied text safe to display: one line of
// printable characters, bounded and redacted.
func cleanModelText(s string, red *Redactor) string {
	s = red.String(ansiEscape.ReplaceAllString(s, ""))
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if runes := []rune(s); len(runes) > maxModelText {
		s = string(runes[:maxModelText-1]) + "…"
	}
	return s
}

var (
	quotedBullet = regexp.MustCompile(`^\s*-\s+"([^"]+)"\s*$`)
	quotedAlias  = regexp.MustCompile(`'([A-Za-z0-9._:/-]+)'`)
)

// claudeAliases are the documented Claude Code model aliases, used when the
// installed version's help does not name any.
var claudeAliases = []string{"sonnet", "opus", "haiku"}

// parseAgentModels reads the model list an agent CLI printed.
func parseAgentModels(agent, out string) []Model {
	out = ansiEscape.ReplaceAllString(out, "")
	switch agent {
	case "copilot":
		// copilot help config documents the model setting with one quoted
		// bullet per model.
		var models []Model
		in := false
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "`model`:") {
				in = true
				continue
			}
			if !in {
				continue
			}
			match := quotedBullet.FindStringSubmatch(line)
			if match == nil {
				break
			}
			models = append(models, Model{ID: match[1]})
		}
		return models
	case "claude":
		// claude --help names its aliases in the --model description.
		var text strings.Builder
		in := false
		for _, line := range strings.Split(out, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "--model ") {
				in = true
			} else if in && strings.HasPrefix(trimmed, "-") {
				break
			}
			if in {
				text.WriteString(line + "\n")
			}
		}
		var models []Model
		seen := map[string]bool{}
		for _, match := range quotedAlias.FindAllStringSubmatch(text.String(), -1) {
			if !seen[match[1]] {
				seen[match[1]] = true
				models = append(models, Model{ID: match[1], Description: "Alias for the latest " + match[1] + " model"})
			}
		}
		if len(models) == 0 {
			for _, alias := range claudeAliases {
				models = append(models, Model{ID: alias, Description: "Alias for the latest " + alias + " model"})
			}
		}
		return models
	case "codex":
		// codex debug models --bundled prints the catalog shipped with the CLI.
		var catalog struct {
			Models []struct {
				Slug        string `json:"slug"`
				DisplayName string `json:"display_name"`
				Description string `json:"description"`
				Visibility  string `json:"visibility"`
			} `json:"models"`
		}
		if decodeJSONFrom(out, '{', &catalog) != nil {
			return nil
		}
		var models []Model
		for _, c := range catalog.Models {
			if c.Visibility != "hide" {
				models = append(models, Model{ID: c.Slug, Name: c.DisplayName, Description: c.Description})
			}
		}
		return models
	case "gemini":
		// gemini models list -o json.
		var entries []struct {
			ID          string `json:"id"`
			ModelID     string `json:"modelId"`
			DisplayName string `json:"displayName"`
			Description string `json:"description"`
		}
		if decodeJSONFrom(out, '[', &entries) != nil {
			return nil
		}
		var models []Model
		for _, e := range entries {
			id := e.ID
			if id == "" {
				id = e.ModelID
			}
			models = append(models, Model{ID: id, Name: e.DisplayName, Description: e.Description})
		}
		return models
	}
	return nil
}

// decodeJSONFrom decodes the first JSON value starting with open, skipping
// any warnings a CLI printed before it.
func decodeJSONFrom(out string, open byte, v any) error {
	i := strings.IndexByte(out, open)
	if i < 0 {
		return fmt.Errorf("no JSON in output")
	}
	return json.NewDecoder(strings.NewReader(out[i:])).Decode(v)
}

// openAINonChat matches OpenAI model IDs Codex cannot use as its model.
var openAINonChat = regexp.MustCompile(`(audio|realtime|tts|transcribe|image|search|embedding|moderation|instruct|dall-e|whisper|davinci|babbage)`)

// parseProviderModels reads a provider's model-list API response.
func parseProviderModels(provider string, body []byte) ([]Model, error) {
	var models []Model
	switch provider {
	case "github-copilot":
		var resp struct {
			Data []struct {
				ID           string `json:"id"`
				Name         string `json:"name"`
				PickerEnable *bool  `json:"model_picker_enabled"`
				Capabilities struct {
					Type string `json:"type"`
				} `json:"capabilities"`
				Policy struct {
					State string `json:"state"`
				} `json:"policy"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Data {
			if (d.PickerEnable != nil && !*d.PickerEnable) || (d.Capabilities.Type != "" && d.Capabilities.Type != "chat") || d.Policy.State == "disabled" {
				continue
			}
			models = append(models, Model{ID: d.ID, Name: d.Name})
		}
	case "anthropic":
		var resp struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Data {
			models = append(models, Model{ID: d.ID, Name: d.DisplayName})
		}
	case "openai":
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Data {
			id := strings.ToLower(d.ID)
			chat := strings.HasPrefix(id, "gpt-") || strings.HasPrefix(id, "codex") || strings.HasPrefix(id, "chatgpt") ||
				len(id) > 1 && id[0] == 'o' && id[1] >= '0' && id[1] <= '9'
			if chat && !openAINonChat.MatchString(id) {
				models = append(models, Model{ID: d.ID})
			}
		}
		slices.SortFunc(models, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	case "gemini":
		var resp struct {
			Models []struct {
				Name        string   `json:"name"`
				DisplayName string   `json:"displayName"`
				Description string   `json:"description"`
				Methods     []string `json:"supportedGenerationMethods"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Models {
			id := strings.TrimPrefix(d.Name, "models/")
			if strings.HasPrefix(id, "gemini") && slices.Contains(d.Methods, "generateContent") {
				models = append(models, Model{ID: id, Name: d.DisplayName, Description: d.Description})
			}
		}
	default:
		return nil, fmt.Errorf("unknown provider %q", provider)
	}
	return models, nil
}
