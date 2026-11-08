package control

import (
	"encoding/json"
	"testing"
)

type statsTestHandler struct {
	Handler
	snapshot StatsSnapshot
}

func (h statsTestHandler) Statistics() StatsSnapshot { return h.snapshot }

func TestStatisticsResponseRoundTrip(t *testing.T) {
	want := StatsSnapshot{Daemon: DaemonStats{State: "running", VMTotal: 1, RSSBytes: 123}, VMs: []VMDetails{{UID: "guest", HostCPUPct: 125}}}
	resp := handleRequest(Request{Action: "stats"}, statsTestHandler{snapshot: want})
	data, err := json.Marshal(resp); if err != nil { t.Fatal(err) }
	var got Response; if err := json.Unmarshal(data, &got); err != nil { t.Fatal(err) }
	if !got.OK || got.Stats == nil || got.Stats.Daemon.RSSBytes != 123 || len(got.Stats.VMs) != 1 || got.Stats.VMs[0].HostCPUPct != 125 { t.Fatalf("statistics round trip: %s", data) }
}

func TestStatisticsUnsupportedHandler(t *testing.T) {
	resp := handleRequest(Request{Action: "stats"}, nil)
	if resp.OK || resp.Error == "" { t.Fatalf("unsupported handler: %+v", resp) }
}