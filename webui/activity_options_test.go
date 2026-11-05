package webui

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
)

func TestActivityDiskAndWakeAPI(t *testing.T) {
	for _, tc := range []struct {
		body  string
		valid bool
		wake  bool
	}{
		{`{"uid":"vm","activity_timeout":"5m","activity_disk_timeout":"15m","wake_on_network":true}`, true, true},
		{`{"uid":"vm","activity_timeout":"5m","activity_disk_timeout":"15m","wake_on_network":false}`, true, false},
		{`{"uid":"vm","activity_timeout":"5m","activity_disk_timeout":"15m"}`, true, true},
		{`{"uid":"vm","activity_timeout":"5m","activity_disk_timeout":"5m"}`, false, false},
		{`{"uid":"vm","activity_timeout":"0","activity_disk_timeout":"15m"}`, false, false},
		{`{"uid":"vm","activity_timeout":"5m","activity_disk_timeout":null}`, false, false},
		{`{"uid":"vm","activity_timeout":"5m","wake_on_network":null}`, false, false},
		{`{"uid":"vm","activity_timeout":"5m","wake_on_network":"true"}`, false, false},
	} {
		calls := 0
		h := newHandler(Service{SetActivityOptions: func(uid string, o control.ActivityOptions) error {
			calls++
			if uid != "vm" || o.Timeout != 5*time.Minute || o.DiskTimeout != 15*time.Minute || o.WakeOnNetwork != tc.wake {
				t.Errorf("uid=%s options=%+v", uid, o)
			}
			return nil
		}}, "", nil)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest("POST", "/api/v1/vms/activity-timeout", strings.NewReader(tc.body)))
		if (resp.Code == 200) != tc.valid || (calls == 1) != tc.valid {
			t.Errorf("body=%s status=%d response=%s calls=%d", tc.body, resp.Code, resp.Body, calls)
		}
	}
}

func TestActivityOptionsStartForm(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start",
		strings.NewReader("uid=vm&activity_timeout=5m&activity_disk_timeout=15m&wake_on_network=false"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, payload, err := parseStartRequest(req)
	if err != nil || payload["activity_disk_timeout"] != "15m" || payload["wake_on_network"] != false {
		t.Fatalf("payload=%v err=%v", payload, err)
	}
}
