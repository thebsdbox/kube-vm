package kubevm

import (
	"time"

	"kube-vm/virtio"
)

const (
	memoryMiB        = uint64(1 << 20)
	memoryStep       = 64 * memoryMiB
	memoryHysteresis = 128 * memoryMiB
	memoryStatsAge   = 15 * time.Second
	memoryPage       = uint64(4096)
)

func freshBalloon(status virtio.BalloonStatus, now time.Time) bool {
	age := now.Sub(status.StatsUpdatedAt)
	return status.Enabled && status.Ready && status.Error == "" && !status.StatsUpdatedAt.IsZero() && age >= 0 && age < memoryStatsAge
}

// memoryTarget uses only observed capacity. Pending balloon requests do not
// constitute reclaimed memory and cannot fund another guest's deflation.
func memoryTarget(status virtio.BalloonStatus, maximum, total, available uint64) uint64 {
	target := status.TargetMemory
	if target < status.MinMemory || target > maximum || status.ActualMemory > maximum {
		return target
	}
	pending := max(target, status.ActualMemory) - min(target, status.ActualMemory)
	if pending >= memoryPage {
		return target
	}
	reserve := max(256*memoryMiB, total/10)
	cushion := max(memoryStep, target/10)
	if available < reserve && status.AvailableMemory > cushion && target > status.MinMemory {
		reclaim := min(memoryStep, reserve-available, status.AvailableMemory-cushion, target-status.MinMemory)
		return target - reclaim/memoryPage*memoryPage
	}
	if available > reserve+memoryHysteresis && status.AvailableMemory < cushion && target < maximum {
		headroom := available - reserve - memoryHysteresis
		// Restrict return to pages the guest has actually surrendered.
		give := min(memoryStep, headroom, maximum-target, maximum-status.ActualMemory)
		return target + give/memoryPage*memoryPage
	}
	return target
}

func cgroupMemoryHeadroom(total, available, limit, current uint64) (uint64, uint64) {
	return min(total, limit), min(available, limit-min(limit, current))
}
