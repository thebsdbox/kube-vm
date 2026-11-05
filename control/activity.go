package control

import (
	"fmt"
	"time"
)

// ParseActivityTimeout accepts Go durations; zero disables automatic pausing.
func ParseActivityTimeout(payload map[string]any) (time.Duration, error) {
	value, present := payload["activity_timeout"]
	if !present {
		return 0, nil
	}
	text, ok := value.(string)
	if !ok {
		return 0, fmt.Errorf("activity_timeout must be a duration string (for example 5m or 0)")
	}
	timeout, err := time.ParseDuration(text)
	if err != nil || timeout < 0 {
		return 0, fmt.Errorf("activity_timeout must be a nonnegative duration (for example 5m or 0)")
	}
	return timeout, nil
}

type activityTimeoutHandler interface {
	SetActivityTimeout(uid string, timeout time.Duration) error
}
