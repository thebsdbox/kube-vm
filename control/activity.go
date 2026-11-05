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

type ActivityOptions struct {
	Timeout       time.Duration
	DiskTimeout   time.Duration
	WakeOnNetwork bool
}

func (o ActivityOptions) Validate() error {
	if o.Timeout < 0 || o.DiskTimeout < 0 {
		return fmt.Errorf("activity timeouts must be nonnegative")
	}
	if o.DiskTimeout != 0 && (o.Timeout == 0 || o.DiskTimeout <= o.Timeout) {
		return fmt.Errorf("activity_disk_timeout must be greater than a nonzero activity_timeout")
	}
	return nil
}

func ParseActivityOptions(payload map[string]any) (ActivityOptions, error) {
	o := ActivityOptions{WakeOnNetwork: true}
	var err error
	o.Timeout, err = ParseActivityTimeout(payload)
	if err != nil {
		return o, err
	}
	if value, exists := payload["activity_disk_timeout"]; exists {
		o.DiskTimeout, err = ParseActivityTimeout(map[string]any{"activity_timeout": value})
		if err != nil {
			return o, fmt.Errorf("activity_disk_timeout: %w", err)
		}
	}
	if value, exists := payload["wake_on_network"]; exists {
		var ok bool
		o.WakeOnNetwork, ok = value.(bool)
		if !ok {
			return o, fmt.Errorf("wake_on_network must be a boolean")
		}
	}
	return o, o.Validate()
}

type activityOptionsHandler interface {
	SetActivityOptions(uid string, options ActivityOptions) error
}
