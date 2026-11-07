package kubevm

import (
	"testing"
	"time"

	"kube-vm/virtio"
)

func TestMemoryTargetFloorsAndWatermarks(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		total, host, guest, target uint64
		actual, minimum, want      uint64
	}{
		{"reclaim step", 2048, 128, 200, 1024, 1024, 512, 960},
		{"floor", 2048, 128, 200, 530, 530, 512, 512},
		{"overreported guest availability", 2048, 128, 4096, 530, 530, 512, 512},
		{"at floor", 2048, 128, 200, 512, 512, 512, 512},
		{"guest cushion", 2048, 128, 102, 1024, 1024, 512, 1024},
		{"spare bound", 2048, 128, 110, 1000, 1000, 512, 990},
		{"reserve bound", 2048, 250, 200, 1024, 1024, 512, 1018},
		{"reserve boundary", 2048, 256, 200, 1024, 1024, 512, 1024},
		{"hysteresis", 2048, 350, 10, 1024, 1024, 512, 1024},
		{"high boundary", 2048, 384, 10, 1024, 1024, 512, 1024},
		{"return step", 2048, 600, 10, 1024, 1024, 512, 1088},
		{"return headroom", 2048, 400, 10, 1024, 1024, 512, 1040},
		{"return max", 2048, 600, 10, 2040, 2040, 512, 2048},
		{"healthy guest", 2048, 600, 200, 1024, 1024, 512, 1024},
		{"pending reclaim", 2048, 600, 10, 1024, 1088, 512, 1024},
		{"pending return", 2048, 600, 10, 1024, 960, 512, 1024},
		{"ten percent reserve", 4096, 350, 200, 1024, 1024, 512, 964},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := virtio.BalloonStatus{
				MinMemory: tc.minimum * memoryMiB, TargetMemory: tc.target * memoryMiB,
				ActualMemory: tc.actual * memoryMiB, AvailableMemory: tc.guest * memoryMiB,
			}
			got := memoryTarget(status, 2048*memoryMiB, tc.total*memoryMiB, tc.host*memoryMiB)
			want := tc.want * memoryMiB
			if tc.name == "ten percent reserve" {
				// 10% of 4096 MiB is fractional; requests round to pages.
				want = status.TargetMemory - ((tc.total*memoryMiB/10-tc.host*memoryMiB)/memoryPage)*memoryPage
			}
			if got != want || got < status.MinMemory || got > 2048*memoryMiB {
				t.Fatalf("got %d, want %d", got, want)
			}
		})
	}
}

func TestFreshBalloonAndPageRounding(t *testing.T) {
	now := time.Now()
	status := virtio.BalloonStatus{Enabled: true, Ready: true, StatsUpdatedAt: now}
	if !freshBalloon(status, now) {
		t.Fatal("fresh enabled balloon skipped")
	}
	status.Error = "guest statistics unavailable"
	if freshBalloon(status, now) {
		t.Fatal("balloon with an error accepted")
	}
	status.Error = ""
	for _, age := range []time.Duration{-time.Second, 15 * time.Second, time.Minute} {
		status.StatsUpdatedAt = now.Add(-age)
		if freshBalloon(status, now) {
			t.Fatalf("invalid stats age accepted: %s", age)
		}
	}
	status.StatsUpdatedAt, status.Ready = now, false
	if freshBalloon(status, now) {
		t.Fatal("missing driver accepted")
	}
	status.Ready, status.Enabled = true, false
	if freshBalloon(status, now) {
		t.Fatal("disabled balloon accepted")
	}
	status.TargetMemory, status.ActualMemory = 1024*memoryMiB, 1024*memoryMiB+100
	status.MinMemory = 512 * memoryMiB
	if got := memoryTarget(status, 2048*memoryMiB, 2048*memoryMiB, 600*memoryMiB); got != 1088*memoryMiB {
		t.Fatalf("page-rounded acknowledgment blocked return: %d", got)
	}
}

func TestCgroupMemoryHeadroom(t *testing.T) {
	for _, tc := range []struct {
		total, available, limit, current, wantTotal, wantAvailable uint64
	}{
		{4096, 2048, 1024, 960, 1024, 64},
		{4096, 32, 1024, 960, 1024, 32},
		{4096, 2048, 1024, 1025, 1024, 0},
		{4096, 2048, 8192, 0, 4096, 2048},
	} {
		total, available := cgroupMemoryHeadroom(tc.total, tc.available, tc.limit, tc.current)
		if total != tc.wantTotal || available != tc.wantAvailable {
			t.Fatalf("got (%d,%d), want (%d,%d)", total, available, tc.wantTotal, tc.wantAvailable)
		}
	}
}
