package kubevm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/vmm"
	"kube-vm/vmnet"
)

func TestActivityTracker(t *testing.T) {
	start := time.Unix(100, 0)
	base := activitySample{at: start, cpuSec: 1, threadIDs: []int{1, 2},
		nics: []vmnet.NICStats{{Name: "tap0"}, {Name: "tap1"}}}
	for _, tc := range []struct {
		name   string
		change func(*activitySample)
		idle   bool
	}{
		{"no activity", func(*activitySample) {}, true},
		{"below CPU threshold", func(s *activitySample) { s.cpuSec += 0.009 }, true},
		{"CPU at threshold", func(s *activitySample) { s.cpuSec = 1.01 }, false},
		{"busy CPU", func(s *activitySample) { s.cpuSec += 0.5 }, false},
		{"RX bytes", func(s *activitySample) { s.nics[0].RXBytes++ }, false},
		{"TX bytes second NIC", func(s *activitySample) { s.nics[1].TXBytes++ }, false},
		{"RX packets", func(s *activitySample) { s.nics[1].RXPackets++ }, false},
		{"TX packets", func(s *activitySample) { s.nics[0].TXPackets++ }, false},
		{"counter reset", func(s *activitySample) { s.cpuSec = 0 }, false},
		{"worker change", func(s *activitySample) { s.threadIDs = []int{3, 4} }, false},
		{"no elapsed time", func(s *activitySample) { s.at = start }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tracker activityTracker
			tracker.observe(base)
			if !tracker.idleSince.IsZero() {
				t.Fatal("first sample counted as idle")
			}
			next := base
			next.at = start.Add(time.Second)
			next.nics = append([]vmnet.NICStats(nil), base.nics...)
			tc.change(&next)
			tracker.observe(next)
			if got := !tracker.idleSince.IsZero(); got != tc.idle {
				t.Fatalf("idle=%v want=%v", got, tc.idle)
			}
		})
	}
}

func TestAutomaticIdlePauseAndResume(t *testing.T) {
	start := time.Unix(100, 0)
	c := &vmController{uid: "vm", vm: &vmm.VM{}, activityTimeout: 3 * time.Second}
	s := &vmServer{vms: map[string]*vmController{"vm": c}}
	observe := func(seconds int, cpu float64, packets uint64) {
		c.activity.observe(activitySample{at: start.Add(time.Duration(seconds) * time.Second), cpuSec: cpu,
			nics: []vmnet.NICStats{{RXPackets: packets}}})
		c.pauseIfIdleLocked(start.Add(time.Duration(seconds)*time.Second), func() error { return c.vm.Pause() })
	}
	observe(0, 0, 0)
	observe(1, 0, 0)
	if c.Status() != "idle" || s.Status("") != "idle" || s.List()[0].State != "idle" || s.vmStats()[0].State != "idle" {
		t.Fatal("idle state not exposed consistently")
	}
	details, err := s.Examine("vm")
	if err != nil || details.State != "idle" || details.ActivityTimeout != "3s" {
		t.Fatalf("details=%+v err=%v", details, err)
	}
	observe(2, 0.5, 0) // CPU resets the continuous idle window.
	if c.Status() != "running" {
		t.Fatal("CPU activity did not leave idle")
	}
	observe(3, 0.5, 0)
	observe(4, 0.5, 1) // Network also resets the window.
	observe(5, 0.5, 1)
	observe(6, 0.5, 1)
	if c.vm.IsPaused() {
		t.Fatal("paused before full timeout elapsed")
	}
	observe(7, 0.5, 1)
	if c.Status() != "paused" || !c.activity.idleSince.IsZero() {
		t.Fatal("did not automatically pause at timeout")
	}
	if err := s.Resume("vm"); err != nil || c.Status() != "running" {
		t.Fatalf("resume: %v, state=%s", err, c.Status())
	}
	observe(8, 0.5, 1)
	observe(9, 0.5, 1)
	if c.Status() != "idle" {
		t.Fatal("resume did not begin a fresh inactivity window")
	}
	if err := s.SetActivityTimeout("vm", 0); err != nil {
		t.Fatal(err)
	}
	observe(10, 0.5, 1)
	observe(100, 0.5, 1)
	if c.Status() != "idle" || c.vm.IsPaused() {
		t.Fatal("disabled timeout paused VM or disabled idle reporting")
	}
	if err := s.PauseWithOptions("vm", control.PauseOptions{}); err != nil {
		t.Fatal(err)
	}
	if c.Status() != "paused" {
		t.Fatal("pause did not take precedence over idle")
	}
}

func TestActivityPolicyValidationAndSampling(t *testing.T) {
	c := &vmController{uid: "vm", vm: &vmm.VM{}, activityTimeout: time.Second}
	s := &vmServer{vms: map[string]*vmController{"vm": c, "stopped": {}}}
	for _, uid := range []string{"missing", "stopped"} {
		if err := s.SetActivityTimeout(uid, time.Second); err == nil {
			t.Fatalf("accepted timeout for %s", uid)
		}
	}
	if err := s.SetActivityTimeout("vm", -time.Second); err == nil {
		t.Fatal("accepted negative timeout")
	}
	if _, err := s.Start("invalid", map[string]any{"activity_timeout": false}); err == nil || !strings.Contains(err.Error(), "activity_timeout") {
		t.Fatalf("invalid timeout reached VM startup: %v", err)
	}
	c.activity.idleSince = time.Now().Add(-time.Hour)
	c.pollActivity() // No worker telemetry must never look idle.
	if c.Status() != "running" {
		t.Fatal("missing counters caused a false idle/pause")
	}
	c.activity.idleSince = time.Now().Add(-time.Hour)
	c.pauseIfIdleLocked(time.Now(), func() error { return errors.New("pause failed") })
	if !strings.Contains(c.lastError, "pause failed") || !c.activity.idleSince.IsZero() {
		t.Fatal("automatic pause failure not surfaced or retry window not reset")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { c.monitorActivity(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("activity monitor did not stop with VM context")
	}
}

func TestAggregateActivityStatePriority(t *testing.T) {
	idle := &vmController{vm: &vmm.VM{}, activity: activityTracker{idleSince: time.Now()}}
	paused := &vmController{vm: &vmm.VM{}}
	if err := paused.vm.Pause(); err != nil {
		t.Fatal(err)
	}

	s := &vmServer{vms: map[string]*vmController{"idle": idle, "paused": paused, "stopped": {}}}
	for range 20 {
		if got := s.Status(""); got != "idle" {
			t.Fatalf("aggregate=%s want idle", got)
		}
	}
	s.vms["active"] = &vmController{vm: &vmm.VM{}}
	if got := s.Status(""); got != "running" {
		t.Fatalf("aggregate=%s want running", got)
	}
}

func TestIdleDiskTimerAndWakePolicy(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	c := &vmController{uid: "vm", vm: &vmm.VM{}}
	s := &vmServer{vms: map[string]*vmController{"vm": c}}
	options := control.ActivityOptions{Timeout: 5 * time.Second, DiskTimeout: 15 * time.Second, WakeOnNetwork: true}
	if err := s.SetActivityOptions("vm", options); err != nil {
		t.Fatal(err)
	}
	c.activity.idleSince = start
	c.pauseIfIdleLocked(start.Add(5*time.Second), func() error {
		return c.vm.Pause(vmm.PauseOptions{WakeOnNetwork: c.activityWakeOnNetwork})
	})
	if !c.vm.IsPaused() || c.autoPausedSince != start {
		t.Fatal("first timer did not preserve original idle epoch")
	}
	c.spillIfIdleLocked(start.Add(14 * time.Second))
	if c.activityDiskAttempted {
		t.Fatal("disk timer fired early")
	}
	c.spillIfIdleLocked(start.Add(15 * time.Second))
	if !c.activityDiskAttempted || c.lastError != "" {
		t.Fatal("second timer did not fire at total idle duration")
	}
	details, err := s.Examine("vm")
	if err != nil || details.ActivityDiskTimeout != "15s" || !details.WakeOnNetwork {
		t.Fatalf("policy metadata=%+v err=%v", details, err)
	}
	// A VMM resume (including network wake) bypasses vmServer.Resume.
	if err := c.vm.Resume(); err != nil {
		t.Fatal(err)
	}
	c.pollActivity()
	if !c.autoPausedSince.IsZero() || c.vm.IsPaused() {
		t.Fatal("network resume retained stale idle deadline")
	}
	if err := s.Pause("vm"); err != nil {
		t.Fatal(err)
	}
	c.spillIfIdleLocked(start.Add(time.Hour))
	if !c.autoPausedSince.IsZero() {
		t.Fatal("manual pause inherited automatic disk timer")
	}
}

func TestIdlePolicyChangesWithVSock(t *testing.T) {
	c := &vmController{vm: &vmm.VM{}, vsockPort: 1024}
	s := &vmServer{vms: map[string]*vmController{"vm": c}}
	o := control.ActivityOptions{Timeout: time.Second, DiskTimeout: 2 * time.Second, WakeOnNetwork: true}
	if err := s.SetActivityOptions("vm", o); err != nil {
		t.Fatalf("VSock disk timer rejected: %v", err)
	}
	c.activity.idleSince = time.Now().Add(-time.Minute)
	c.pauseIfIdleLocked(time.Now(), func() error { return c.vm.Pause() })
	c.spillIfIdleLocked(time.Now())
	if !c.activityDiskAttempted || !c.vm.IsPaused() {
		t.Fatal("VSock idle disk timer did not fire")
	}
	if err := s.Resume("vm"); err != nil {
		t.Fatal(err)
	}
	o.DiskTimeout = time.Second
	if err := s.SetActivityOptions("vm", o); err == nil {
		t.Fatal("accepted equal timers")
	}
	o.DiskTimeout = 0
	if err := s.SetActivityOptions("vm", o); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseWithOptions("vm", control.PauseOptions{WakeOnNetwork: true}); err != nil {
		t.Fatal(err)
	}
	o.WakeOnNetwork = false
	if err := s.SetActivityOptions("vm", o); err != nil {
		t.Fatalf("could not update paused wake policy: %v", err)
	}
	if err := s.Resume("vm"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActivityOptions("vm", o); err != nil {
		t.Fatal(err)
	}
	c.activity.idleSince = time.Now().Add(-time.Minute)
	c.pauseIfIdleLocked(time.Now(), func() error { return c.vm.Pause() })
	o.WakeOnNetwork = true
	if err := s.SetActivityOptions("vm", o); err != nil {
		t.Fatalf("could not enable wake on paused VM: %v", err)
	}
}
