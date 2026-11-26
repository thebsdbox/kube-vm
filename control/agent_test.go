package control

import (
	"encoding/json"
	"errors"
	"testing"
)

type agentHandlerStub struct {
	Handler
	actor, op string
	err       error
}

func (s *agentHandlerStub) Agent(actor, op string, payload map[string]any) (any, error) {
	s.actor, s.op = actor, op
	if s.err != nil {
		return nil, s.err
	}
	return map[string]any{"name": payload["name"]}, nil
}

func TestAgentActionDelegatesAndReturnsData(t *testing.T) {
	stub := &agentHandlerStub{}
	resp := handleRequest(Request{Action: "agent", Payload: map[string]any{"op": "session.get", "actor": "cli:alice", "name": "demo"}}, stub)
	if !resp.OK || stub.op != "session.get" || stub.actor != "cli:alice" {
		t.Fatalf("response %+v, stub %+v", resp, stub)
	}
	var data map[string]any
	if err := json.Unmarshal(resp.Data, &data); err != nil || data["name"] != "demo" {
		t.Fatalf("data = %s (%v)", resp.Data, err)
	}

	stub.err = errors.New("agent session \"x\" not found")
	if resp := handleRequest(Request{Action: "agent", Payload: map[string]any{"op": "session.get"}}, stub); resp.OK || resp.Error != stub.err.Error() {
		t.Fatalf("error response = %+v", resp)
	}
	if resp := handleRequest(Request{Action: "agent", Payload: map[string]any{"op": "overview"}}, &pauseHandlerStub{}); resp.OK || resp.Error == "" {
		t.Fatalf("unsupported daemon response = %+v", resp)
	}
}
