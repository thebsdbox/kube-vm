package control

import (
	"fmt"
	"math"
	"strconv"
)

// ParseMemoryOptions validates launch memory settings before disks or backends open.
// An omitted floor selects half the configured memory when balancing is enabled.
func ParseMemoryOptions(payload map[string]any) (enabled bool, minimum int, err error) {
	if value, present := payload["memory_balancing"]; present {
		var ok bool
		enabled, ok = value.(bool)
		if !ok {
			return false, 0, fmt.Errorf("memory_balancing must be a boolean")
		}
	}
	value, explicit := payload["memory_min"]
	if !enabled {
		if explicit {
			return false, 0, fmt.Errorf("memory_min requires memory_balancing")
		}
		return false, 0, nil
	}
	maximum := 1024
	if value, present := payload["mem"]; present {
		if text, ok := value.(string); ok {
			parsed, parseErr := strconv.Atoi(text)
			if parseErr != nil {
				return false, 0, fmt.Errorf("mem must be an integer MiB value")
			}
			value = parsed
		}
		maximum, err = memoryMiB(value)
		if err != nil {
			return false, 0, fmt.Errorf("mem: %w", err)
		}
	}
	if maximum <= 0 {
		return false, 0, fmt.Errorf("mem must be positive")
	}
	minimum = max(1, maximum/2)
	if explicit {
		minimum, err = memoryMiB(value)
		if err != nil {
			return false, 0, fmt.Errorf("memory_min: %w", err)
		}
	}
	if minimum <= 0 || minimum > maximum {
		return false, 0, fmt.Errorf("memory_min must be positive and no greater than mem")
	}
	return enabled, minimum, nil
}

// ParseNestedVirtualization validates the opt-in nested CPU feature request.
func ParseNestedVirtualization(payload map[string]any) (bool, error) {
	value, present := payload["nested_virtualization"]
	if !present {
		return false, nil
	}
	enabled, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("nested_virtualization must be a boolean")
	}
	return enabled, nil
}

func memoryMiB(value any) (int, error) {
	switch value := value.(type) {
	case int:
		if value >= 0 && uint64(value) <= uint64(math.MaxInt)>>20 {
			return value, nil
		}
	case float64:
		if !math.IsNaN(value) && value >= 0 && value <= float64(math.MaxInt>>20) && math.Trunc(value) == value {
			return int(value), nil
		}
	}
	return 0, fmt.Errorf("must be an integer MiB value that fits host memory addressing")
}
