package kubevm

import (
	"context"
	"strings"
	"testing"
)

func TestRunRejectsHostForwardsInServerMode(t *testing.T) {
	err := Run(context.Background(), Options{ServerMode: true, VSOCKForwards: []string{"5500=/run/supervisor.sock"}})
	if err == nil || !strings.Contains(err.Error(), "local mode") {
		t.Fatalf("server mode accepted host forwarding: %v", err)
	}
}

func TestRunValidatesHostForwardBeforeOpeningAssets(t *testing.T) {
	err := Run(context.Background(), Options{VSOCKForwards: []string{"5500=relative"}})
	if err == nil || !strings.Contains(err.Error(), "vsock-connect") {
		t.Fatalf("invalid host forwarding was not rejected: %v", err)
	}
}
