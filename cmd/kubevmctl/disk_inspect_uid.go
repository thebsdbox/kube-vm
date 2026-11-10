package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"kube-vm/control"
)

type inspectionVMTarget struct {
	UID       string
	Index     int
	Base      string
	Overlay   string
	StartedAt string
}

func resolveInspectionVM(socket, prefix string, index int) (*inspectionVMTarget, error) {
	resolved, err := resolveVMUID(socket, prefix)
	if err != nil {
		return nil, err
	}
	details, err := examineInspectionVM(socket, resolved)
	if err != nil {
		return nil, err
	}
	target, err := selectInspectionDisk(details.Block, index)
	if err != nil {
		return nil, fmt.Errorf("VM %q: %w", resolved, err)
	}
	target.UID, target.StartedAt = resolved, details.StartedAt
	return target, nil
}

func examineInspectionVM(socket, targetUID string) (*control.VMDetails, error) {
	resp, err := controlDial(socket, "examine", map[string]any{"uid": targetUID})
	if err != nil {
		return nil, fmt.Errorf("examine VM %q: %w", targetUID, err)
	}
	if !resp.OK {
		if resp.Error != "" {
			return nil, fmt.Errorf("examine VM %q: %s", targetUID, resp.Error)
		}
		return nil, fmt.Errorf("examine VM %q failed", targetUID)
	}
	if resp.VM == nil || resp.VM.UID != targetUID {
		return nil, fmt.Errorf("examine VM %q returned missing or mismatched VM details", targetUID)
	}
	if resp.VM.State != "stopped" && resp.VM.State != "paused" {
		return nil, fmt.Errorf("VM %q is %q; stop or pause it before disk inspection (the command does not change VM state)", targetUID, resp.VM.State)
	}
	return resp.VM, nil
}

// A second check catches common resume/restart/disk-selection races. It is not
// an acquisition lock; same-size writes or resume-and-pause can still escape it.
func verifyInspectionVM(socket string, target *inspectionVMTarget) error {
	details, err := examineInspectionVM(socket, target.UID)
	if err != nil {
		return fmt.Errorf("cannot verify VM stayed stable during inspection: %w", err)
	}
	current, err := selectInspectionDisk(details.Block, target.Index)
	if err != nil {
		return fmt.Errorf("VM storage changed during inspection: %w", err)
	}
	if details.StartedAt != target.StartedAt || current.Base != target.Base || current.Overlay != target.Overlay {
		return fmt.Errorf("VM %q restarted or changed disks during inspection; use stable offline copies", target.UID)
	}
	return nil
}

func selectInspectionDisk(specs []string, index int) (*inspectionVMTarget, error) {
	if index < -1 {
		return nil, fmt.Errorf("disk index must be nonnegative")
	}
	if index >= len(specs) {
		return nil, fmt.Errorf("block index %d is out of range (VM has %d configured blocks)", index, len(specs))
	}
	candidates := make([]*inspectionVMTarget, 0)
	for i, spec := range specs {
		if index >= 0 && i != index {
			continue
		}
		base, overlay, cow, err := inspectionCOWPaths(spec)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", i, err)
		}
		if !cow {
			if index >= 0 {
				return nil, fmt.Errorf("block %d is not a local CoW disk", index)
			}
			continue
		}
		candidates = append(candidates, &inspectionVMTarget{Index: i, Base: base, Overlay: overlay})
	}
	switch len(candidates) {
	case 0:
		return nil, fmt.Errorf("VM has no local CoW disk; use --base and --overlay for offline evidence")
	case 1:
		return candidates[0], nil
	default:
		indices := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			indices = append(indices, strconv.Itoa(candidate.Index))
		}
		return nil, fmt.Errorf("multiple CoW disks at block indices %s; select one with --disk", strings.Join(indices, ", "))
	}
}

// Match vmconfig's canonical cow: and legacy local ?overlay= forms without
// invoking its writable device opener. Relative paths are ambiguous across
// daemon/CLI working directories, so UID discovery refuses to guess them.
func inspectionCOWPaths(spec string) (base, overlay string, cow bool, err error) {
	u, err := url.Parse(strings.TrimSpace(spec))
	if err != nil {
		return "", "", false, fmt.Errorf("parse block specification: %w", err)
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", "", false, fmt.Errorf("parse block query: %w", err)
	}
	overlays := query["overlay"]
	cow = u.Scheme == "cow" || len(overlays) != 0
	if !cow {
		return "", "", false, nil
	}
	if u.Scheme != "cow" && u.Scheme != "file" && u.Scheme != "" {
		return "", "", false, fmt.Errorf("CoW inspection requires local file storage")
	}
	if len(overlays) != 1 || overlays[0] == "" {
		return "", "", false, fmt.Errorf("CoW disk requires exactly one nonempty overlay path")
	}
	base, overlay = u.Path, overlays[0]
	if base == "" {
		base = u.Opaque
	}
	if base == "" {
		return "", "", false, fmt.Errorf("CoW disk is missing its base path")
	}
	if !filepath.IsAbs(base) || !filepath.IsAbs(overlay) {
		return "", "", false, fmt.Errorf("CoW paths are relative to the daemon's working directory; provide explicit absolute --base and --overlay paths instead of --uid")
	}
	return base, overlay, true, nil
}