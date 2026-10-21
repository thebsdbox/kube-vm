package kubevm

import (
	"errors"
	"testing"
	"time"
)

func TestWaitForGuestShutdown(t *testing.T) {
	done := make(chan struct{})
	close(done)
	forced := false
	if err := waitForGuestShutdown(done, time.Second, func() error {
		forced = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if forced {
		t.Fatal("forced stop after guest shutdown completed")
	}
}

func TestWaitForGuestShutdownFallsBackToForceStop(t *testing.T) {
	forceErr := errors.New("force failed")
	forced := false
	err := waitForGuestShutdown(make(chan struct{}), time.Millisecond, func() error {
		forced = true
		return forceErr
	})
	if !forced || !errors.Is(err, forceErr) {
		t.Fatalf("forced=%t err=%v, want force error %v", forced, err, forceErr)
	}
}
