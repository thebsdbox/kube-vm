package control

import (
	"errors"
	"testing"
	"time"
)

func TestParseActivityTimeout(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  time.Duration
		valid bool
	}{
		{"0", 0, true}, {"0s", 0, true}, {"5m", 5 * time.Minute, true},
		{"1h30m", 90 * time.Minute, true}, {"500ms", 500 * time.Millisecond, true},
		{"-1s", 0, false}, {"", 0, false}, {"5", 0, false},
		{"999999999999999h", 0, false}, {nil, 0, false}, {true, 0, false},
		{float64(10), 0, false}, {[]any{}, 0, false},
	} {
		got, err := ParseActivityTimeout(map[string]any{"activity_timeout": tc.value})
		if (err == nil) != tc.valid || got != tc.want {
			t.Errorf("%#v: got %s, %v; want %s valid=%v", tc.value, got, err, tc.want, tc.valid)
		}
	}
	if got, err := ParseActivityTimeout(nil); got != 0 || err != nil {
		t.Fatalf("omitted timeout = %s, %v", got, err)
	}
}

type activityHandlerStub struct {
	Handler
	uid     string
	timeout time.Duration
	err     error
	calls   int
}

func (h *activityHandlerStub) Status(string) string { return "idle" }
func (h *activityHandlerStub) SetActivityTimeout(uid string, timeout time.Duration) error {
	h.uid, h.timeout = uid, timeout
	h.calls++
	return h.err
}

func TestActivityTimeoutControl(t *testing.T) {
	h := &activityHandlerStub{}
	resp := handleRequest(Request{Action: "activity-timeout", Payload: map[string]any{
		"uid": "vm", "activity_timeout": "5m",
	}}, h)
	if !resp.OK || resp.State != "idle" || h.uid != "vm" || h.timeout != 5*time.Minute || h.calls != 1 {
		t.Fatalf("response=%+v handler=%+v", resp, h)
	}
	for _, payload := range []map[string]any{nil, {"activity_timeout": -1}, {"activity_timeout": "-1s"}} {
		if resp := handleRequest(Request{Action: "activity-timeout", Payload: payload}, h); resp.OK || h.calls != 1 {
			t.Fatalf("invalid request accepted: %+v", resp)
		}
	}
	h.err = errors.New("missing VM")
	if resp := handleRequest(Request{Action: "activity-timeout", Payload: map[string]any{"activity_timeout": "0"}}, h); resp.OK || resp.Error != h.err.Error() {
		t.Fatalf("error lost: %+v", resp)
	}
	if resp := handleRequest(Request{Action: "activity-timeout", Payload: map[string]any{"activity_timeout": "0"}}, legacyPauseHandler{}); resp.OK {
		t.Fatal("unsupported policy silently accepted")
	}
}
