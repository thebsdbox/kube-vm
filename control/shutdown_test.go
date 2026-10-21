package control

import (
	"errors"
	"testing"
)

type shutdownHandlerStub struct {
	Handler
	gracefulCalls int
	forceCalls    int
	err           error
}

func (h *shutdownHandlerStub) Status(string) string { return "running" }
func (h *shutdownHandlerStub) GracefulShutdown(string) error {
	h.gracefulCalls++
	return h.err
}
func (h *shutdownHandlerStub) Shutdown(string) error {
	h.forceCalls++
	return h.err
}

func TestStopActionsSelectGracefulAndForce(t *testing.T) {
	handler := &shutdownHandlerStub{}
	if resp := handleRequest(Request{Action: "stop", Payload: map[string]any{"uid": "vm"}}, handler); !resp.OK {
		t.Fatalf("graceful stop: %+v", resp)
	}
	if resp := handleRequest(Request{Action: "kill", Payload: map[string]any{"uid": "vm"}}, handler); !resp.OK {
		t.Fatalf("force stop: %+v", resp)
	}
	if handler.gracefulCalls != 1 || handler.forceCalls != 1 {
		t.Fatalf("graceful calls=%d force calls=%d", handler.gracefulCalls, handler.forceCalls)
	}
	handler.err = errors.New("stop failed")
	if resp := handleRequest(Request{Action: "stop"}, handler); resp.OK || resp.Error != handler.err.Error() {
		t.Fatalf("graceful stop error: %+v", resp)
	}
}
