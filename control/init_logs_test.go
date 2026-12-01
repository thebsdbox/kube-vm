package control

import (
	"encoding/json"
	"errors"
	"math"
	"testing"

	"kube-vm/pkg/guestlog"
)

type initLogHandlerStub struct {
	Handler
	uid   string
	after uint64
	err   error
}

func (h *initLogHandlerStub) InitLogs(uid string, after uint64) (guestlog.Snapshot, error) {
	h.uid, h.after = uid, after
	if h.err != nil {
		return guestlog.Snapshot{}, h.err
	}
	return guestlog.Snapshot{Enabled: true, Port: 1025, Next: 3, Entries: []guestlog.Entry{{Seq: 3, Level: "ERROR", Message: "mount failed"}}}, nil
}

func TestInitLogsRequest(t *testing.T) {
	h := &initLogHandlerStub{}
	resp := handleRequest(Request{Action: "init-logs", Payload: map[string]any{"uid": "guest", "after": float64(2)}}, h)
	if !resp.OK || resp.UID != "guest" || resp.InitLogs == nil || h.uid != "guest" || h.after != 2 {
		t.Fatalf("response=%+v handler=%+v", resp, h)
	}
	if got := resp.InitLogs.Entries; len(got) != 1 || got[0].Message != "mount failed" {
		t.Fatalf("entries = %+v", got)
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Response
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.InitLogs == nil || decoded.InitLogs.Next != 3 {
		t.Fatalf("round trip = %+v, %v (%s)", decoded, err, encoded)
	}

	h.err = errors.New("vm: instance not found")
	if resp := handleRequest(Request{Action: "init-logs", Payload: map[string]any{"uid": "gone"}}, h); resp.OK || resp.Error != h.err.Error() {
		t.Fatalf("error lost: %+v", resp)
	}
	h.uid = ""
	if resp := handleRequest(Request{Action: "init-logs"}, h); resp.OK || h.uid != "" {
		t.Fatalf("missing UID accepted: %+v", resp)
	}
	if resp := handleRequest(Request{Action: "init-logs", Payload: map[string]any{"uid": "guest"}}, struct{ Handler }{}); resp.OK || resp.Error == "" {
		t.Fatalf("legacy handler accepted init-logs: %+v", resp)
	}
}

func TestInitLogsAfter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    uint64
		wantErr bool
	}{
		{"missing", nil, 0, false},
		{"null", map[string]any{"after": nil}, 0, false},
		{"zero", map[string]any{"after": float64(0)}, 0, false},
		{"cursor", map[string]any{"after": float64(41)}, 41, false},
		{"negative", map[string]any{"after": float64(-1)}, 0, true},
		{"fraction", map[string]any{"after": 1.5}, 0, true},
		{"nan", map[string]any{"after": math.NaN()}, 0, true},
		{"huge", map[string]any{"after": 1e300}, 0, true},
		{"string", map[string]any{"after": "4"}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := InitLogsAfter(tc.payload)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("InitLogsAfter(%v) = %d, %v", tc.payload, got, err)
			}
		})
	}
}
