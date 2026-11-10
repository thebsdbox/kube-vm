package control

import (
	"errors"
	"testing"
)

type memoryProtectionHandler struct {
	Handler
	uid string
	err error
}

func (h *memoryProtectionHandler) ProtectMemory(uid string) error {
	h.uid = uid
	return h.err
}

func TestProtectMemoryRequest(t *testing.T) {
	request := Request{Action: "protect-memory", Payload: map[string]any{"uid": "guest"}}
	if response := handleRequest(request, struct{ Handler }{}); response.OK || response.Error == "" {
		t.Fatal("legacy daemon accepted unprotected injection")
	}
	h := &memoryProtectionHandler{}
	if response := handleRequest(request, h); !response.OK || h.uid != "guest" {
		t.Fatalf("response=%+v target=%q", response, h.uid)
	}
	h.err = errors.New("swap enabled")
	if response := handleRequest(request, h); response.OK || response.Error != h.err.Error() {
		t.Fatalf("response=%+v", response)
	}
}
