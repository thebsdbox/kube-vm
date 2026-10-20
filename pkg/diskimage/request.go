package diskimage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	MaxProvisionEntries = 128
	MaxProvisionBytes   = 4 << 20
)

// RequestEntry carries file contents, not host paths, in a one-shot start request.
// Data is base64-encoded by encoding/json. Mode is an octal permission string.
type RequestEntry struct {
	Path      string `json:"path"`
	Data      []byte `json:"data,omitempty"`
	Mode      string `json:"mode,omitempty"`
	UID       int    `json:"uid,omitempty"`
	GID       int    `json:"gid,omitempty"`
	Directory bool   `json:"directory,omitempty"`
}

// ParseEntries validates the wire representation without including file contents
// or unknown field values in errors. Directory entries precede file entries.
func ParseEntries(value any) ([]Entry, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 2*MaxProvisionBytes {
		return nil, fmt.Errorf("invalid or oversized provisioning request")
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, fmt.Errorf("provision must be an array of entries")
	}
	var requests []RequestEntry
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&requests); err != nil {
		return nil, fmt.Errorf("invalid provisioning entries: check fields, types, and base64 data")
	}
	if len(requests) > MaxProvisionEntries {
		return nil, fmt.Errorf("provision supports at most %d entries", MaxProvisionEntries)
	}
	entries := make([]Entry, 0, len(requests))
	seen := make(map[string]bool, len(requests))
	total := 0
	for i, request := range requests {
		mode := os.FileMode(0o600)
		if request.Directory {
			mode = 0o700
		}
		if request.Mode != "" {
			n, err := strconv.ParseUint(strings.TrimPrefix(request.Mode, "0o"), 8, 32)
			if err != nil || n > 0o777 {
				return nil, fmt.Errorf("provision entry %d: mode must be octal permissions between 0000 and 0777", i+1)
			}
			mode = os.FileMode(n)
		}
		entry := Entry{
			Path: request.Path, Data: request.Data, Mode: mode,
			UID: request.UID, GID: request.GID, Directory: request.Directory,
		}
		if err := validateEntry(entry); err != nil {
			return nil, fmt.Errorf("provision entry %d: invalid guest path, permissions, ownership, or directory data", i+1)
		}
		if seen[entry.Path] {
			return nil, fmt.Errorf("provision entry %d: duplicate guest path", i+1)
		}
		seen[entry.Path] = true
		total += len(entry.Data)
		if total > MaxProvisionBytes {
			return nil, fmt.Errorf("provision file contents exceed %d bytes", MaxProvisionBytes)
		}
		entries = append(entries, entry)
	}
	ordered := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		if entry.Directory {
			ordered = append(ordered, entry)
		}
	}
	for _, entry := range entries {
		if !entry.Directory {
			ordered = append(ordered, entry)
		}
	}
	return ordered, nil
}
