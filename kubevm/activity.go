package kubevm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"kube-vm/control"
	"kube-vm/hoststats"
	"kube-vm/vmm"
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
	return s.SetActivityOptions(uid, control.ActivityOptions{Timeout: timeout, WakeOnNetwork: true})
}

func (s *vmServer) SetActivityOptions(uid string, options control.ActivityOptions) (err error) {
	if err := options.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	c := s.vms[uid]
	s.mu.Unlock()
	if c == nil {
		return errors.New("vm: instance is not running")
	}
	c.mu.Lock()
	defer func() {
		c.mu.Unlock()
		if err == nil {
			err = s.persistController(c)
		}
	}()
	if c.vm == nil || c.shuttingDown {
		return errors.New("vm: instance is not running")
	}
	if err := c.vm.SetPausedNetworkWake(options.WakeOnNetwork); err != nil {
		return err
	}
	c.activityTimeout = options.Timeout
	c.activityDiskTimeout = options.DiskTimeout
	c.activityWakeOnNetwork = options.WakeOnNetwork
	c.logger().Info("VM activity policy updated", "idle_timeout", options.Timeout, "disk_timeout", options.DiskTimeout, "wake_on_network", options.WakeOnNetwork)
	c.activity = activityTracker{}
	if !c.autoPausedSince.IsZero() {
		c.autoPausedSince = time.Now()
		c.activityDiskAttempted = false
	}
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
	if c.vm == nil || c.shuttingDown {
		c.activity = activityTracker{}
		c.autoPausedSince = time.Time{}
		return
	}
	if c.vm.IsPaused() {
		c.spillIfIdleLocked(now)
		c.activity = activityTracker{}
		return
	}
	if !c.autoPausedSince.IsZero() {
		c.autoPausedSince = time.Time{}
		c.activity = activityTracker{}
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
				c.logger().Warn("VM activity monitoring unavailable", "error", err)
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
	c.pauseIfIdleLocked(now, func() error {
		return c.vm.Pause(vmm.PauseOptions{WakeOnNetwork: c.activityWakeOnNetwork})
	})
}

func (c *vmController) pauseIfIdleLocked(now time.Time, pause func() error) {
	if c.activityTimeout == 0 || c.activity.idleSince.IsZero() || now.Sub(c.activity.idleSince) < c.activityTimeout {
		return
	}
	if err := pause(); err != nil {
		c.lastError = fmt.Sprintf("automatic idle pause: %v", err)
		c.logger().Error("VM automatic idle pause failed", "error", err)
	} else {
		c.autoPausedSince = c.activity.idleSince
		c.activityDiskAttempted = false
		c.logger().Info("VM paused after idle timeout", "idle_timeout", c.activityTimeout, "wake_on_network", c.activityWakeOnNetwork)
	}

	c.activity = activityTracker{}
}

func (c *vmController) spillIfIdleLocked(now time.Time) {
	if c.autoPausedSince.IsZero() || c.activityDiskTimeout == 0 || c.activityDiskAttempted ||
		now.Sub(c.autoPausedSince) < c.activityDiskTimeout {
		return
	}
	c.activityDiskAttempted = true
	paused, err := c.vm.SpillPausedRAM()
	if err != nil {
		c.lastError = fmt.Sprintf("automatic idle disk pause: %v", err)
		c.logger().Error("VM automatic RAM spill failed", "error", err)
	} else if paused {
		c.logger().Info("VM RAM spilled to disk after idle timeout", "disk_timeout", c.activityDiskTimeout)
	} else {
		c.autoPausedSince = time.Time{}
	}
}
