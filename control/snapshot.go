package control

import "fmt"

// SnapshotOptions selects plaintext output for save, or plaintext input for
// restore. Restore must still authenticate encrypted input and must not change
// the resumed VM's default encryption policy.
type SnapshotOptions struct {
	NoEncryption bool `json:"no_encryption,omitempty"`
}

// ParseSnapshotOptions accepts only a boolean; omission keeps encryption enabled.
func ParseSnapshotOptions(payload map[string]any) (SnapshotOptions, error) {
	var opts SnapshotOptions
	if value, present := payload["no_encryption"]; present {
		b, ok := value.(bool)
		if !ok {
			return opts, fmt.Errorf("no_encryption must be a boolean")
		}
		opts.NoEncryption = b
	}
	return opts, nil
}

// SaveOptionsHandler optionally supports explicit snapshot output options.
type SaveOptionsHandler interface {
	SaveWithOptions(uid, path string, opts SnapshotOptions) error
}

// RestoreOptionsHandler optionally supports explicit snapshot input options.
type RestoreOptionsHandler interface {
	RestoreWithOptions(uid, path string, opts SnapshotOptions) error
}
