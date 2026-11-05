package control

import (
	"testing"
	"time"
)

func TestActivityOptionsValidation(t *testing.T) {
	for _, tc := range []struct {
		payload map[string]any
		valid   bool
	}{
		{nil, true},
		{map[string]any{"activity_timeout": "5m"}, true},
		{map[string]any{"activity_timeout": "5m", "activity_disk_timeout": "15m"}, true},
		{map[string]any{"activity_timeout": "5m", "activity_disk_timeout": "0", "wake_on_network": false}, true},
		{map[string]any{"activity_timeout": "5m", "activity_disk_timeout": "5m"}, false},
		{map[string]any{"activity_timeout": "5m", "activity_disk_timeout": "1m"}, false},
		{map[string]any{"activity_timeout": "0", "activity_disk_timeout": "15m"}, false},
		{map[string]any{"activity_disk_timeout": "-1s"}, false},
		{map[string]any{"activity_disk_timeout": 15}, false},
		{map[string]any{"activity_disk_timeout": nil}, false},
		{map[string]any{"wake_on_network": "true"}, false},
		{map[string]any{"wake_on_network": nil}, false},
	} {
		_, err := ParseActivityOptions(tc.payload)
		if (err == nil) != tc.valid {
			t.Errorf("payload=%v err=%v want valid=%v", tc.payload, err, tc.valid)
		}
	}
	o, err := ParseActivityOptions(map[string]any{"activity_timeout": "5m", "activity_disk_timeout": "15m"})
	if err != nil || o.Timeout != 5*time.Minute || o.DiskTimeout != 15*time.Minute || !o.WakeOnNetwork {
		t.Fatalf("options=%+v err=%v", o, err)
	}
}

type activityOptionsStub struct {
	Handler
	options ActivityOptions
	calls   int
}

func (h *activityOptionsStub) Status(string) string { return "idle" }
func (h *activityOptionsStub) SetActivityOptions(_ string, options ActivityOptions) error {
	h.options = options
	h.calls++
	return nil
}

func TestActivityOptionsControl(t *testing.T) {
	h := &activityOptionsStub{}
	payload := map[string]any{"uid": "vm", "activity_timeout": "5m", "activity_disk_timeout": "15m", "wake_on_network": true}
	resp := handleRequest(Request{Action: "activity-timeout", Payload: payload}, h)
	if !resp.OK || h.calls != 1 || h.options.DiskTimeout != 15*time.Minute || !h.options.WakeOnNetwork {
		t.Fatalf("response=%+v handler=%+v", resp, h)
	}
	payload["activity_disk_timeout"] = "1m"
	if resp := handleRequest(Request{Action: "activity-timeout", Payload: payload}, h); resp.OK || h.calls != 1 {
		t.Fatal("invalid timer order reached handler")
	}
	payload["activity_disk_timeout"] = "15m"
	if resp := handleRequest(Request{Action: "activity-timeout", Payload: payload}, &activityHandlerStub{}); resp.OK {
		t.Fatal("legacy handler silently ignored disk/wake options")
	}
}
