package control

import (
	"errors"
	"testing"
)

type deleteHandlerStub struct {
	Handler
	uid string
	err error
}

func (h *deleteHandlerStub) Delete(uid string) error {
	h.uid = uid
	return h.err
}

func TestDeleteRequest(t *testing.T) {
	h := &deleteHandlerStub{}
	resp := handleRequest(Request{Action: "delete", Payload: map[string]any{"uid": "guest"}}, h)
	if !resp.OK || resp.UID != "guest" || h.uid != "guest" {
		t.Fatalf("response=%+v handler=%+v", resp, h)
	}
	h.err = errors.New("only stopped VMs can be deleted")
	resp = handleRequest(Request{Action: "delete", Payload: map[string]any{"uid": "guest"}}, h)
	if resp.OK || resp.Error != h.err.Error() {
		t.Fatalf("error lost: %+v", resp)
	}
	h.uid = ""
	if resp := handleRequest(Request{Action: "delete"}, h); resp.OK || h.uid != "" {
		t.Fatalf("missing UID accepted: %+v", resp)
	}
	if resp := handleRequest(Request{Action: "delete", Payload: map[string]any{"uid": "guest"}}, struct{ Handler }{}); resp.OK || resp.Error == "" {
		t.Fatalf("legacy handler accepted deletion: %+v", resp)
	}
}
