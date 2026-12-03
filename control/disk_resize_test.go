package control

import (
	"errors"
	"testing"
)

type diskResizeHandlerStub struct {
	Handler
	uid  string
	disk int
	size int64
	err  error
}

func (h *diskResizeHandlerStub) Status(string) string { return "running" }

func (h *diskResizeHandlerStub) ResizeDisk(uid string, disk int, size int64) (DiskResizeResult, error) {
	h.uid, h.disk, h.size = uid, disk, size
	return DiskResizeResult{UID: uid, Disk: 1, SizeBytes: size, Live: true}, h.err
}

func TestDiskResizeRequest(t *testing.T) {
	h := &diskResizeHandlerStub{}
	resp := handleRequest(Request{Action: "disk-resize", Payload: map[string]any{"uid": "guest", "size": "10G"}}, h)
	if !resp.OK || resp.DiskResize == nil || resp.DiskResize.SizeBytes != 10<<30 || h.disk != -1 || h.uid != "guest" {
		t.Fatalf("response=%+v handler=%+v", resp, h)
	}
	resp = handleRequest(Request{Action: "disk-resize", Payload: map[string]any{"uid": "guest", "disk": float64(2), "size": float64(1 << 30)}}, h)
	if !resp.OK || h.disk != 2 || h.size != 1<<30 {
		t.Fatalf("numeric options lost: %+v %+v", resp, h)
	}
	h.err = errors.New("cannot shrink")
	if resp := handleRequest(Request{Action: "disk-resize", Payload: map[string]any{"uid": "guest", "size": "1G"}}, h); resp.OK || resp.Error != h.err.Error() {
		t.Fatalf("error lost: %+v", resp)
	}
	h.uid = ""
	for _, payload := range []map[string]any{
		{"size": "10G"},
		{"uid": "guest"},
		{"uid": "guest", "size": "10 bananas"},
		{"uid": "guest", "size": "1000"},
		{"uid": "guest", "size": "10G", "disk": -1.0},
		{"uid": "guest", "size": "10G", "disk": 1.5},
		{"uid": "guest", "size": "10G", "disk": "1"},
	} {
		if resp := handleRequest(Request{Action: "disk-resize", Payload: payload}, h); resp.OK || h.uid != "" {
			t.Fatalf("invalid request %v accepted: %+v", payload, resp)
		}
	}
	if resp := handleRequest(Request{Action: "disk-resize", Payload: map[string]any{"uid": "guest", "size": "10G"}}, struct{ Handler }{}); resp.OK || resp.Error == "" {
		t.Fatalf("legacy handler accepted resize: %+v", resp)
	}
}
