package vmconfig

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"kube-vm/virtio"
)

// ParseDiskSize parses a guest disk size: a byte count or a number with a
// binary suffix (K, M, G, T or P, optionally followed by "i" and/or "B"; all
// are powers of 1024, so "10G" and "10GiB" are both 10*2^30 bytes). Sizes must
// be positive multiples of 512 bytes and at most virtio.MaxCOWDiskSize.
func ParseDiskSize(value string) (int64, error) {
	invalid := fmt.Errorf("invalid disk size %q; use bytes or a suffix such as 10G", value)
	number := strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(value)), "B")
	binaryUnit := strings.HasSuffix(number, "I")
	number = strings.TrimSuffix(number, "I")
	shift := 0
	if n := len(number); n > 0 {
		if i := strings.IndexByte("KMGTP", number[n-1]); i >= 0 {
			shift, number = 10*(i+1), number[:n-1]
		} else if binaryUnit {
			return 0, invalid
		}
	}
	if number == "" || strings.Trim(number, "0123456789.") != "" || strings.Count(number, ".") > 1 {
		return 0, invalid
	}
	amount, err := strconv.ParseFloat(number, 64)
	if err != nil || amount <= 0 {
		return 0, invalid
	}
	bytes := amount * math.Pow(2, float64(shift))
	if bytes > float64(virtio.MaxCOWDiskSize) {
		return 0, fmt.Errorf("disk size %q exceeds the %d byte limit", value, virtio.MaxCOWDiskSize)
	}
	size := int64(bytes)
	if float64(size) != bytes || size%512 != 0 {
		return 0, fmt.Errorf("disk size %q must be a whole multiple of 512 bytes", value)
	}
	return size, nil
}

// DiskSizeOption reads the optional disk_size start option: a size string
// accepted by ParseDiskSize or a JSON number of bytes. Zero means unset.
func DiskSizeOption(payload map[string]any) (int64, error) {
	size, err := ParseDiskSizeValue(payload["disk_size"])
	if err != nil {
		return 0, fmt.Errorf("disk_size: %w", err)
	}
	return size, nil
}

// ParseDiskSizeValue parses a size string accepted by ParseDiskSize or a JSON
// number of bytes. Nil, empty strings and zero return zero (unset).
func ParseDiskSizeValue(value any) (int64, error) {
	var bytes float64
	switch value := value.(type) {
	case nil:
		return 0, nil
	case string:
		if strings.TrimSpace(value) == "" {
			return 0, nil
		}
		return ParseDiskSize(value)
	case float64:
		bytes = value
	case int:
		bytes = float64(value)
	case int64:
		bytes = float64(value)
	default:
		return 0, fmt.Errorf("must be a size string or a number of bytes")
	}
	if bytes == 0 {
		return 0, nil
	}
	return ParseDiskSize(strconv.FormatFloat(bytes, 'f', -1, 64))
}

// ApplyDiskSize records a minimum size on the VM's root copy-on-write disk:
// the overlay of baseDisk when set, otherwise the only writable CoW block.
func ApplyDiskSize(blocks []string, baseDisk string, size int64) ([]string, error) {
	var resolved string
	if strings.TrimSpace(baseDisk) != "" {
		var err error
		if resolved, err = ResolveBaseDisk(baseDisk); err != nil {
			return nil, err
		}
	}
	target, matches := -1, 0
	for i, spec := range blocks {
		base, _, ok := ParseCOWBlockSpec(spec)
		if !ok || resolved != "" && filepath.Clean(base) != filepath.Clean(resolved) {
			continue
		}
		target, matches = i, matches+1
	}
	if matches != 1 {
		return nil, fmt.Errorf("disk_size requires a base disk or exactly one writable copy-on-write block (found %d)", matches)
	}
	out := append([]string(nil), blocks...)
	spec, err := SetBlockSpecSize(out[target], size)
	if err != nil {
		return nil, err
	}
	out[target] = spec
	return out, nil
}

// ParseCOWBlockSpec returns the local base and overlay paths of a writable
// copy-on-write block spec (cow:BASE?overlay=OVERLAY or BASE?overlay=OVERLAY).
func ParseCOWBlockSpec(spec string) (basePath, overlayPath string, ok bool) {
	spec, ro := strings.CutSuffix(strings.TrimSpace(spec), ":ro")
	u, err := url.Parse(spec)
	if err != nil || ro || u.Host != "" || u.User != nil ||
		(u.Scheme != "cow" && u.Scheme != "file" && u.Scheme != "") {
		return "", "", false
	}
	basePath, overlayPath = localBlockPath(u), u.Query().Get("overlay")
	if basePath == "" || overlayPath == "" {
		return "", "", false
	}
	return basePath, overlayPath, true
}

// BlockSpecSize returns the minimum guest-visible size requested by a
// copy-on-write spec's size= option, or zero when none is set.
func BlockSpecSize(spec string) (int64, error) {
	spec, _ = strings.CutSuffix(strings.TrimSpace(spec), ":ro")
	u, err := url.Parse(spec)
	if err != nil {
		return 0, fmt.Errorf("kube-vm: parse block device %q: %w", spec, err)
	}
	value := u.Query().Get("size")
	if value == "" {
		return 0, nil
	}
	return ParseDiskSize(value)
}

// SetBlockSpecSize records a minimum guest-visible size (in bytes) on a
// writable copy-on-write block spec. Starting the VM grows the overlay to at
// least this size; larger overlays are left unchanged.
func SetBlockSpecSize(spec string, size int64) (string, error) {
	if _, _, ok := ParseCOWBlockSpec(spec); !ok {
		return "", fmt.Errorf("kube-vm: disk size requires a writable copy-on-write block, got %q", spec)
	}
	if size <= 0 || size%512 != 0 || size > virtio.MaxCOWDiskSize {
		return "", fmt.Errorf("kube-vm: invalid disk size %d", size)
	}
	prefix, rawQuery, _ := strings.Cut(strings.TrimSpace(spec), "?")
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", fmt.Errorf("kube-vm: parse block device %q: %w", spec, err)
	}
	q.Set("size", strconv.FormatInt(size, 10))
	return prefix + "?" + q.Encode(), nil
}

// GrowCOWBlockSpec grows the overlay of a stopped VM's writable copy-on-write
// block spec and returns its previous guest-visible size. Callers must ensure
// no running VM has the overlay open.
func GrowCOWBlockSpec(spec string, size int64) (previous int64, err error) {
	basePath, overlayPath, ok := ParseCOWBlockSpec(spec)
	if !ok {
		return 0, fmt.Errorf("kube-vm: disk size requires a writable copy-on-write block, got %q", spec)
	}
	base, err := os.Open(basePath)
	if err != nil {
		return 0, fmt.Errorf("kube-vm: open COW base file %q: %w", basePath, err)
	}
	defer base.Close()
	overlay, err := os.OpenFile(overlayPath, os.O_RDWR, 0)
	if err != nil {
		return 0, fmt.Errorf("kube-vm: open block overlay %q: %w", overlayPath, err)
	}
	defer func() {
		if closeErr := overlay.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("kube-vm: close block overlay %q: %w", overlayPath, closeErr)
		}
	}()
	cow, err := virtio.OpenCOWStorage(&virtio.FileStorage{File: base}, overlay)
	if err != nil {
		return 0, fmt.Errorf("kube-vm: open block overlay %q: %w", overlayPath, err)
	}
	if previous, err = cow.Size(); err != nil {
		return 0, err
	}
	if err := cow.Grow(size); err != nil {
		return 0, err
	}
	return previous, nil
}

// EncodeCOWBlockSpec builds the canonical block spec for a copy-on-write disk.
func EncodeCOWBlockSpec(basePath, overlayPath string) (string, error) {
	basePath = strings.TrimSpace(basePath)
	overlayPath = strings.TrimSpace(overlayPath)
	if basePath == "" {
		return "", fmt.Errorf("kube-vm: COW base path is required")
	}
	if overlayPath == "" {
		return "", fmt.Errorf("kube-vm: COW overlay path is required")
	}
	q := url.Values{}
	q.Set("overlay", overlayPath)
	return "cow:" + basePath + "?" + q.Encode(), nil
}

// MergeBlockSpecs appends canonical COW block specs generated from BASE=OVERLAY
// inputs onto an existing set of raw block specs.
func MergeBlockSpecs(blocks, cowBlocks []string) ([]string, error) {
	out := make([]string, 0, len(blocks)+len(cowBlocks))
	for _, block := range blocks {
		block = strings.TrimSpace(block)
		if block != "" {
			out = append(out, block)
		}
	}
	for _, raw := range cowBlocks {
		base, overlay, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok || strings.TrimSpace(base) == "" || strings.TrimSpace(overlay) == "" {
			return nil, fmt.Errorf("invalid COW block %q; want BASE=OVERLAY", raw)
		}
		spec, err := EncodeCOWBlockSpec(base, overlay)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}
