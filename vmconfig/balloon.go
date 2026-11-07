package vmconfig

import (
	"errors"
	"fmt"
	"math"
)

func ValidateMemoryBalancingOptions(enabled bool, minimumMiB, memoryMiB int) error {
	if minimumMiB < 0 {
		return errors.New("kube-vm: minimum memory must not be negative")
	}
	if !enabled && minimumMiB != 0 {
		return errors.New("kube-vm: minimum memory requires memory balancing")
	}
	if memoryMiB <= 0 {
		memoryMiB = 1024
	}
	if enabled && (memoryMiB > math.MaxInt>>20 || minimumMiB > math.MaxInt>>20) {
		return errors.New("kube-vm: memory settings exceed host addressable memory")
	}
	if enabled && minimumMiB > memoryMiB {
		return fmt.Errorf("kube-vm: minimum memory %d MiB exceeds configured memory %d MiB", minimumMiB, memoryMiB)
	}
	return nil
}
