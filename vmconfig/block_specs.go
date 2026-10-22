package vmconfig

import (
	"fmt"
	"net/url"
	"strings"
)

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
	u, err := url.Parse(basePath)
	if err != nil {
		return "", fmt.Errorf("invalid COW base URL")
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		if u.Host == "" || u.Fragment != "" {
			return "", fmt.Errorf("remote COW base requires a host and no fragment")
		}
		q.Set("base", basePath)
		return "cow:?" + q.Encode(), nil
	}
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
		raw = strings.TrimSpace(raw)
		// Preserve local overlay names containing '='. Remote URL queries need
		// the final separator; their overlay names cannot contain '='.
		separator := strings.IndexByte(raw, '=')
		remote, err := url.Parse(raw)
		if err == nil && (remote.Scheme == "http" || remote.Scheme == "https") && remote.RawQuery != "" {
			separator = strings.LastIndexByte(raw, '=')
		}
		if separator < 1 || separator == len(raw)-1 {
			return nil, fmt.Errorf("invalid COW block; want BASE=OVERLAY")
		}
		base, overlay := raw[:separator], raw[separator+1:]
		spec, err := EncodeCOWBlockSpec(base, overlay)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}
