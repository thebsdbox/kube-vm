package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/virtio"
)

func TestStatsRegisteredInRootCommand(t *testing.T) {
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"stats", "--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kubevmctl stats [uid]", "--metric", "--watch"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("stats help missing %q: %s", want, out.String())
		}
	}
}

func statsFixture() control.StatsSnapshot {
	return control.StatsSnapshot{
		Daemon: control.DaemonStats{State: "running", StartedAt: "daemon", VMTotal: 1, HostCPUPct: 25, RSSBytes: 64 << 20, GoRoutines: 10},
		VMs: []control.VMDetails{{UID: "guest", StartedAt: "boot", State: "running", NumCPU: 4, HostCPUPct: 150, HostMemBytes: 1 << 30,
			NICs: []control.VMNIC{{Name: "eth0", Mode: "nat", RXBytes: 100, TXBytes: 200, RXPackets: 10, TXPackets: 20}},
			Storage: []virtio.BlockStats{{Spec: "disk", ReadBytes: 100, WriteBytes: 200, CompletedOps: 10, IOTimeNS: 10_000_000}},
		}},
	}
}

func TestStatsHistoryRatesAndWeightedLatency(t *testing.T) {
	h := statsHistory{limit: 720, window: time.Hour}
	at := time.Unix(100, 0)
	first := statsFixture()
	first.VMs[0].Storage = append(first.VMs[0].Storage, virtio.BlockStats{Spec: "disk2"})
	h.record(first, at)
	if _, ok := h.samples[0].points["all"].values["read"]; ok { t.Fatal("first sample fabricated a rate") }
	next := statsFixture()
	next.VMs[0].NICs[0].RXBytes += 500
	next.VMs[0].NICs[0].RXPackets += 25
	next.VMs[0].Storage[0].ReadBytes += 1000
	next.VMs[0].Storage[0].CompletedOps += 10
	next.VMs[0].Storage[0].IOTimeNS += 20_000_000
	next.VMs[0].Storage = append(next.VMs[0].Storage, virtio.BlockStats{Spec: "disk2", CompletedOps: 30, IOTimeNS: 120_000_000})
	h.record(next, at.Add(5*time.Second))
	v := h.samples[1].points["all"].values
	for key, want := range map[string]float64{"rx": 100, "rxPackets": 5, "read": 200, "iops": 8, "latency": 3.5, "cpu": 25, "memory": 64 << 20} {
		if math.Abs(v[key]-want) > 1e-9 { t.Errorf("%s = %v, want %v", key, v[key], want) }
	}
	if got := h.samples[1].points["vm:guest"].values["cpu"]; got != 150 { t.Fatalf("multicore CPU was clamped: %v", got) }
}

func TestStatsHistoryRejectsRestartResetAndReplacement(t *testing.T) {
	for _, change := range []string{"restart", "reset", "replacement", "gap", "removed"} {
		t.Run(change, func(t *testing.T) {
			h := statsHistory{limit: 10, window: time.Hour}; at := time.Unix(100, 0)
			h.record(statsFixture(), at)
			next := statsFixture(); elapsed := 5*time.Second
			switch change {
			case "restart": next.VMs[0].StartedAt = "new-boot"
			case "reset": next.VMs[0].Storage[0].ReadBytes = 0; next.VMs[0].NICs[0].RXBytes = 0
			case "replacement": next.VMs[0].Storage[0].Spec = "new-disk"; next.VMs[0].NICs[0].Name = "new-nic"
			case "gap": elapsed = 30*time.Second
			case "removed": next.VMs = nil
			}
			h.record(next, at.Add(elapsed))
			for _, key := range []string{"read", "rx"} { if _, ok := h.samples[1].points["all"].values[key]; ok { t.Errorf("%s rate survived %s", key, change) } }
		})
	}
}

func TestStatsHistoryRetentionAndMissingDevices(t *testing.T) {
	h := statsHistory{limit: 2, window: time.Hour}; at := time.Unix(100, 0)
	h.record(statsFixture(), at)
	empty := statsFixture(); empty.VMs[0].NICs = nil
	h.record(empty, at.Add(time.Second))
	h.record(statsFixture(), at.Add(2*time.Second))
	if len(h.samples) != 2 { t.Fatalf("retained %d samples", len(h.samples)) }
	if _, ok := h.samples[1].points["vm:guest:nic:0"].values["rx"]; ok { t.Fatal("reappearing NIC fabricated throughput") }
	h.record(empty, at.Add(2*time.Second))
	if len(h.samples) != 2 { t.Fatal("non-increasing timestamp accepted") }
	h.window = time.Second
	h.record(empty, at.Add(4*time.Second))
	if len(h.samples) != 1 { t.Fatal("old time-window samples retained") }
}

func TestStatsDashboardUnitsSourcesAndEmptyFleet(t *testing.T) {
	h := statsHistory{limit: 10, window: time.Minute}; h.record(statsFixture(), time.Unix(100, 0))
	text := renderStatsDashboard(&h, "vm:guest", statsMetrics, 100, 4, false)
	for _, want := range []string{"Host CPU", "Memory", "Storage IOPS", "Network packet rate", "Waiting for samples", "1.0 GiB", "guest", "NIC eth0", "Disk 1"} { if !strings.Contains(text, want) { t.Errorf("missing %q in %s", want, text) } }
	if strings.Contains(text, "\x1b") { t.Fatal("non-terminal output contains escape sequences") }
	empty := statsFixture(); empty.VMs = nil; empty.Daemon.VMTotal = 0
	h.record(empty, time.Unix(105, 0))
	text = renderStatsDashboard(&h, "all", statsMetrics, 120, 4, false)
	if !strings.Contains(text, "No VMs") || !strings.Contains(text, "64.0 MiB") { t.Fatal("empty fleet lost daemon statistics") }
}

func TestStatsCommandTimedRefreshAndCancellation(t *testing.T) {
	old, oldUID := controlDial, uid
	uid = ""
	t.Cleanup(func() { controlDial, uid = old, oldUID })
	snapshot := statsFixture()
	controlDial = func(string, string, map[string]any) (control.Response, error) { return control.Response{OK: true, Stats: &snapshot}, nil }
	cmd := newStatsCmd(); var out bytes.Buffer; cmd.SetOut(&out)
	cmd.SetArgs([]string{"--samples=2", "--interval=10ms", "--metric=cpu"})
	start := time.Now()
	if err := cmd.Execute(); err != nil { t.Fatal(err) }
	if time.Since(start) < 10*time.Millisecond { t.Fatal("samples collected without a refresh interval") }
	if strings.Count(out.String(), "KUBE-VM") != 2 { t.Fatalf("expected two frames: %s", out.String()) }
	ctx, cancel := context.WithCancel(context.Background()); cancel()
	cmd = newStatsCmd(); cmd.SetContext(ctx); cmd.SetOut(&out); cmd.SetArgs([]string{"--watch"})
	if err := cmd.Execute(); err != nil { t.Fatal(err) }
}

func TestStatsInstanceTableUsesRemainingTerminalRows(t *testing.T) {
	snapshot := statsFixture()
	snapshot.VMs = nil
	for i := 0; i < 50; i++ {
		snapshot.VMs = append(snapshot.VMs, control.VMDetails{UID: fmt.Sprintf("instance-%02d", i), State: "running"})
	}
	h := statsHistory{limit: 10, window: time.Minute}
	h.record(snapshot, time.Unix(100, 0))
	short := renderStatsDashboard(&h, "all", nil, 100, 4, true, 18)
	tall := renderStatsDashboard(&h, "all", nil, 100, 4, true, 28)
	if !strings.Contains(short, "instance-04") {
		t.Fatalf("table still capped at three instances: %s", short)
	}
	if strings.Count(tall, "instance-") <= strings.Count(short, "instance-") {
		t.Fatal("taller terminal did not show additional instances")
	}
	for _, tc := range []struct{ text string; rows int }{{short, 18}, {tall, 28}} {
		if got := statsScreenRows(tc.text, 100); got != tc.rows {
			t.Errorf("dashboard used %d rows, want all %d remaining rows", got, tc.rows)
		}
	}
	plain := renderStatsDashboard(&h, "all", nil, 100, 4, false, 18)
	if !strings.Contains(plain, "instance-49") { t.Fatal("plain output truncated instances") }
}

func TestStatsScreenRowsAccountsForWrappingAndColor(t *testing.T) {
	if got := statsScreenRows("\x1b[32m123456\x1b[0m\n\nabc\n", 5); got != 4 {
		t.Fatalf("physical rows = %d, want 4", got)
	}
}

func TestStatsCommandValidation(t *testing.T) {
	for _, args := range [][]string{{"--interval=0s"}, {"--history=1"}, {"--height=0"}, {"--metric=unknown"}, {"--once", "--watch"}} {
		cmd := newStatsCmd(); cmd.SetOut(&bytes.Buffer{}); cmd.SetErr(&bytes.Buffer{}); cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil { t.Errorf("accepted %v", args) }
	}
}