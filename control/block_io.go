package control

import (
	"fmt"
	"math"

	"kube-vm/vmconfig"
)

// ParseIOUringOptions reads host-only block acceleration options from a start request.
func ParseIOUringOptions(payload map[string]any) (bool, int, error) {
	enabled := false
	if value, exists := payload["io_uring_block"]; exists {
		var ok bool
		enabled, ok = value.(bool)
		if !ok {
			return false, 0, fmt.Errorf("io_uring_block must be a boolean")
		}
	}
	depth := vmconfig.DefaultIOUringQueueDepth
	if !enabled {
		return false, depth, nil
	}
	if value, exists := payload["io_uring_queue_depth"]; exists {
		switch value := value.(type) {
		case int:
			depth = value
		case float64:
			if math.IsNaN(value) || value < 0 || value > 256 || math.Trunc(value) != value {
				return false, 0, fmt.Errorf("io_uring_queue_depth must be an integer between 1 and 256 (0 uses 32)")
			}
			depth = int(value)
		default:
			return false, 0, fmt.Errorf("io_uring_queue_depth must be an integer")
		}
	}
	if err := vmconfig.ValidateIOUringOptions(enabled, depth); err != nil {
		return false, 0, err
	}
	if depth == 0 {
		depth = vmconfig.DefaultIOUringQueueDepth
	}
	return enabled, depth, nil
}
