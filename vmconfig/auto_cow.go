package vmconfig

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// AutoCOWEnabled validates the reusable request without allocating storage.
func AutoCOWEnabled(payload map[string]any) (bool, error) {
	value, present := payload["auto_cow"]
	if !present {
		return false, nil
	}
	enabled, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("auto_cow must be a boolean")
	}
	if !enabled {
		return false, nil
	}
	if snapshot, _ := payload["snapshot"].(string); strings.TrimSpace(snapshot) != "" {
		return false, fmt.Errorf("automatic CoW cannot be combined with snapshots")
	}
	base, _ := payload["base_disk"].(string)
	customBase, _ := payload["cow_base"].(string)
	blocks := false
	switch values := payload["block"].(type) {
	case []string:
		for _, spec := range values {
			blocks = blocks || strings.TrimSpace(spec) != ""
		}
	case []any:
		for _, value := range values {
			spec, _ := value.(string)
			blocks = blocks || strings.TrimSpace(spec) != ""
		}
	case string:
		blocks = strings.TrimSpace(values) != ""
	}
	if strings.TrimSpace(base) == "" && strings.TrimSpace(customBase) == "" && !blocks {
		return false, fmt.Errorf("automatic CoW requires a base disk or local block image")
	}
	return true, nil
}

// PrepareAutoCOW wraps writable local file specs, leaving read-only, remote,
// memory and explicit CoW devices unchanged. Per-block names prevent equal base
// basenames from sharing an overlay. Provisioning owns exclusive file creation
// and gets a new name when an earlier launch's overlay exists; ordinary starts
// reserve private 0600 files and may reuse existing overlays.
// Cleanup removes only newly allocated storage, never an existing overlay.
func PrepareAutoCOW(uid string, specs []string, provisioning bool) (out []string, cleanup func(), err error) {
	cleanup = func() {}
	if err = ValidateStorageUID(uid); err != nil {
		return
	}
	type candidate struct {
		index int
		base  string
		info  os.FileInfo
	}
	var candidates []candidate
	out = append([]string(nil), specs...)
	for i, spec := range specs {
		text, ro := strings.CutSuffix(strings.TrimSpace(spec), ":ro")
		if ro || text == "" {
			continue
		}
		u, parseErr := url.Parse(text)
		if parseErr != nil {
			return nil, cleanup, fmt.Errorf("automatic CoW block %d: %w", i, parseErr)
		}
		if u.Scheme != "" && u.Scheme != "file" {
			continue
		}
		query, parseErr := url.ParseQuery(u.RawQuery)
		if parseErr != nil {
			return nil, cleanup, fmt.Errorf("automatic CoW block %d: invalid query", i)
		}
		if query.Get("overlay") != "" {
			continue
		}
		if u.Host != "" || u.User != nil || u.Fragment != "" || len(query) != 0 {
			return nil, cleanup, fmt.Errorf("automatic CoW block %d requires a local path without authority, fragment or query", i)
		}
		base := u.Path
		if base == "" {
			base = u.Opaque
		}
		if base == "" {
			return nil, cleanup, fmt.Errorf("automatic CoW block %d is missing a base path", i)
		}
		base, parseErr = filepath.Abs(base)
		if parseErr != nil {
			return nil, cleanup, parseErr
		}
		info, statErr := os.Stat(base)
		if statErr != nil {
			return nil, cleanup, fmt.Errorf("inspect automatic CoW base: %w", statErr)
		}
		if !info.Mode().IsRegular() {
			return nil, cleanup, fmt.Errorf("automatic CoW base must be a regular file")
		}
		candidates = append(candidates, candidate{i, base, info})
	}
	if len(candidates) == 0 {
		return out, cleanup, nil
	}
	root, err := filepath.Abs(effectiveVMDiskDir())
	if err != nil {
		return nil, cleanup, err
	}
	if err = os.MkdirAll(root, 0o755); err != nil {
		return nil, cleanup, err
	}
	directory := filepath.Join(root, uid)
	createdDir := false
	if err = os.Mkdir(directory, 0o700); err == nil {
		createdDir = true
	} else if !errors.Is(err, os.ErrExist) {
		return nil, cleanup, err
	}
	var created []string
	cleanup = func() {
		for _, path := range created {
			_ = os.Remove(path)
		}
		if createdDir {
			_ = os.Remove(directory)
		}
	}
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, cleanup, fmt.Errorf("automatic CoW storage directory must be a real directory")
	}
	for _, candidate := range candidates {
		// A path-derived suffix also prevents reusing a previous base's overlay
		// when the same UID/index is deliberately relaunched with another base.
		overlay := filepath.Join(directory, autoCOWOverlayName(candidate.index, candidate.base))
		existing, statErr := os.Lstat(overlay)
		if statErr == nil && provisioning {
			// A provisioned relaunch needs a new overlay; earlier ones are kept.
			if overlay, err = freshProvisioningPath(directory, filepath.Base(overlay)); err != nil {
				return nil, cleanup, err
			}
		} else if statErr == nil {
			if !existing.Mode().IsRegular() || os.SameFile(existing, candidate.info) {
				return nil, cleanup, fmt.Errorf("automatic CoW overlay must be a fresh absent file for provisioning, or an existing regular file")
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, cleanup, statErr
		} else if !provisioning {
			file, createErr := os.OpenFile(overlay, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
			if createErr != nil {
				return nil, cleanup, createErr
			}
			created = append(created, overlay)
			if err = file.Close(); err != nil {
				return nil, cleanup, err
			}
		}
		out[candidate.index], err = EncodeCOWBlockSpec(candidate.base, overlay)
		if err != nil {
			return nil, cleanup, err
		}
	}
	return out, cleanup, nil
}

func autoCOWOverlayName(index int, base string) string {
	return fmt.Sprintf("block-%d-%x.overlay", index, sha256.Sum256([]byte(base)))
}
