package kubevm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"kube-vm/hoststats"
	"kube-vm/vmnet"
)

const idleCPUPercent = 1.0

type activitySample struct {
	at        time.Time
	cpuSec    float64
	threadIDs []int
	nics      []vmnet.NICStats
}

type activityTracker struct {
	previous  *activitySample
	idleSince time.Time
}

func (a *activityTracker) observe(sample activitySample) {
	previous := a.previous
	a.previous = &sample
	if previous == nil || !sample.at.After(previous.at) ||
		!slices.Equal(sample.threadIDs, previous.threadIDs) ||
		sample.cpuSec < previous.cpuSec ||
		!slices.Equal(sample.nics, previous.nics) ||
		(sample.cpuSec-previous.cpuSec)/sample.at.Sub(previous.at).Seconds()*100 >= idleCPUPercent {
		a.idleSince = time.Time{}
		return
	}
	if a.idleSince.IsZero() {
		a.idleSince = previous.at
	}
}

func (s *vmServer) SetActivityTimeout(uid string, timeout time.Duration) error {
	if timeout < 0 {
		return errors.New("vm: activity timeout cannot be negative")
	}
	s.mu.Lock()
	c := s.vms[uid]
	s.mu.Unlock()
	if c == nil {
		return errors.New("vm: instance is not running")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vm == nil || c.shuttingDown {
		return errors.New("vm: instance is not running")
	}
	c.activityTimeout = timeout
	c.activity = activityTracker{}
	return nil
}

func (c *vmController) monitorActivity(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	c.pollActivity()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.pollActivity()
		}
	}
}

func (c *vmController) pollActivity() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.vm == nil || c.shuttingDown || c.vm.IsPaused() {
		c.activity = activityTracker{}
		return
	}
	sample := activitySample{at: now, threadIDs: c.vm.ThreadIDs()}
	if len(sample.threadIDs) == 0 || len(sample.threadIDs) != c.numCPU {
		// Workers may not have started yet; absent telemetry is not inactivity.
		c.activity = activityTracker{}
		return
	}
	for _, tid := range sample.threadIDs {
		sec, err := hoststats.ReadTaskCPUSec(tid)
		if err != nil {
			c.activity = activityTracker{}
			message := fmt.Sprintf("read VM activity CPU counters: %v", err)
			if c.activityError != message {
				c.activityError, c.lastError = message, message
				logVM(c.uid, "activity", "%s", message)
			}
			return
		}
		sample.cpuSec += sec
	}
	c.activityError = ""
	for _, nic := range c.nics {
		if nic == nil {
			c.activity = activityTracker{}
			return
		}
		sample.nics = append(sample.nics, nic.Snapshot())
	}
	c.activity.observe(sample)
	c.pauseIfIdleLocked(now, func() error { return c.vm.Pause() })
}

func (c *vmController) pauseIfIdleLocked(now time.Time, pause func() error) {
	if c.activityTimeout == 0 || c.activity.idleSince.IsZero() || now.Sub(c.activity.idleSince) < c.activityTimeout {
		return
	}
	if err := pause(); err != nil {
		c.lastError = fmt.Sprintf("automatic idle pause: %v", err)
		logVM(c.uid, "activity", "%s", c.lastError)
	} else {
		logVM(c.uid, "activity", "automatically paused after %s idle", c.activityTimeout)
	}
	c.activity = activityTracker{}
}
