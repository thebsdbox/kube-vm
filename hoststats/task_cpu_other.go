//go:build !linux

package hoststats

import "fmt"

func ReadTaskCPUSec(tid int) (float64, error) {
	return 0, fmt.Errorf("host task CPU metrics are only supported on linux")
}

func ReadGlobalCPUPct() (float64, error) {
	return 0, fmt.Errorf("global host CPU metrics are only supported on linux")
}

func ReadProcessRSSBytes() (uint64, error) {
	return 0, fmt.Errorf("process RSS metrics are only supported on linux")
}
