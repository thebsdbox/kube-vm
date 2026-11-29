package agentic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"kube-vm/pkg/agentic/egress"
)

// Resolve maps a session ID or name to its ID.
func (m *Manager) Resolve(ref string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[ref] != nil {
		return ref, nil
	}
	for id, s := range m.sessions {
		if s.Name == ref || s.VMUID == ref {
			return id, nil
		}
	}
	return "", fmt.Errorf("agent session %q not found", ref)
}

func decodeInto(payload map[string]any, v any) error {
	fields := map[string]any{}
	for k, val := range payload {
		if k != "op" && k != "actor" {
			fields[k] = val
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return fmt.Errorf("invalid agent request: %w", err)
	}
	return nil
}

// ControlActor builds the audit actor for a control-socket client. The
// client-reported user is advisory; the socket's file permissions are the
// actual access control.
func ControlActor(reported string) string {
	reported = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '@' {
			return r
		}
		return -1
	}, reported)
	if len(reported) > 64 {
		reported = reported[:64]
	}
	if reported == "" {
		reported = "unknown"
	}
	return "cli:" + reported
}

// Dispatch serves the "agent" control action used by kubevmctl.
func (m *Manager) Dispatch(actor, op string, payload map[string]any) (any, error) {
	session := func(key string) (string, error) {
		ref, _ := payload[key].(string)
		if ref == "" {
			return "", fmt.Errorf("%s is required", key)
		}
		return m.Resolve(ref)
	}
	switch op {
	case "overview":
		return m.Overview(), nil
	case "catalog":
		return map[string]any{"catalog": Catalog(), "presets": Presets}, nil
	case "secret.list":
		return map[string]any{"secrets": m.Secrets()}, nil
	case "secret.put":
		var req struct {
			Name        string `json:"name"`
			Env         string `json:"env"`
			Description string `json:"description"`
			Value       string `json:"value"`
		}
		if err := decodeInto(payload, &req); err != nil {
			return nil, err
		}
		secret, err := m.PutSecret(actor, req.Name, req.Env, req.Description, []byte(req.Value))
		return map[string]any{"secret": secret}, err
	case "secret.delete":
		name, _ := payload["name"].(string)
		return map[string]any{}, m.DeleteSecret(actor, name)
	case "session.list":
		return map[string]any{"sessions": m.Sessions()}, nil
	case "session.get":
		id, err := session("id")
		if err != nil {
			return nil, err
		}
		s, err := m.Session(id)
		return map[string]any{"session": s}, err
	case "session.create":
		var req CreateRequest
		if err := decodeInto(payload, &req); err != nil {
			return nil, err
		}
		s, err := m.Create(actor, req)
		return map[string]any{"session": s}, err
	case "session.delete":
		id, err := session("id")
		if err != nil {
			return nil, err
		}
		return map[string]any{}, m.Delete(actor, id)
	case "session.inject":
		id, err := session("id")
		if err != nil {
			return nil, err
		}
		s, err := m.Inject(actor, id)
		return map[string]any{"session": s}, err
	case "session.log":
		id, err := session("id")
		if err != nil {
			return nil, err
		}
		offset, _ := payload["offset"].(float64)
		data, next, done, err := m.ProvisionLog(id, int64(offset))
		return map[string]any{"data": data, "offset": next, "done": done}, err
	case "egress.get":
		id, err := session("id")
		if err != nil {
			return nil, err
		}
		return m.Egress(id)
	case "egress.set":
		id, err := session("id")
		if err != nil {
			return nil, err
		}
		var req struct {
			ID     string        `json:"id"`
			Policy egress.Policy `json:"policy"`
		}
		if err := decodeInto(payload, &req); err != nil {
			return nil, err
		}
		policy, err := m.SetEgress(actor, id, req.Policy)
		return map[string]any{"policy": policy}, err
	case "prompt.submit":
		var req PromptRequest
		if err := decodeInto(payload, &req); err != nil {
			return nil, err
		}
		id, err := m.Resolve(req.Session)
		if err != nil {
			return nil, err
		}
		req.Session = id
		it, err := m.Prompt(actor, req)
		return map[string]any{"interaction": it, "session": id}, err
	case "prompt.stream":
		id, err := session("session")
		if err != nil {
			return nil, err
		}
		prompt, _ := payload["id"].(string)
		offset, _ := payload["offset"].(float64)
		return m.Stream(id, prompt, int64(offset))
	case "prompt.cancel":
		id, err := session("session")
		if err != nil {
			return nil, err
		}
		prompt, _ := payload["id"].(string)
		return map[string]any{}, m.CancelPrompt(actor, id, prompt)
	case "models.list":
		id, err := session("session")
		if err != nil {
			return nil, err
		}
		agent, _ := payload["agent"].(string)
		refresh, _ := payload["refresh"].(bool)
		return m.Models(actor, id, agent, refresh)
	case "audit.list":
		var id string
		if ref, _ := payload["session"].(string); ref != "" {
			// Deleted sessions keep their audit trail, so accept raw IDs too.
			resolved, err := m.Resolve(ref)
			if err != nil {
				resolved = ref
			}
			id = resolved
		}
		limit, _ := payload["limit"].(float64)
		return map[string]any{"events": m.Audit(id, int(limit))}, nil
	case "audit.verify":
		return m.VerifyAudit(), nil
	default:
		return nil, errors.New("unknown agent operation " + fmt.Sprintf("%q", op))
	}
}
