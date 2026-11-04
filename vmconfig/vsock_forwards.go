package vmconfig

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// ParseVSockForwards parses operator-owned PORT=/absolute/host.sock mappings.
func ParseVSockForwards(specs []string) (map[uint32]string, error) {
	forwards := make(map[uint32]string, len(specs))
	for _, spec := range specs {
		portText, path, ok := strings.Cut(spec, "=")
		port, err := strconv.ParseUint(portText, 10, 32)
		if !ok || err != nil || port == 0 || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			return nil, fmt.Errorf("kube-vm: invalid vsock-connect %q: expected PORT=/absolute/host.sock", spec)
		}
		if _, exists := forwards[uint32(port)]; exists {
			return nil, fmt.Errorf("kube-vm: duplicate vsock-connect port %d", port)
		}
		forwards[uint32(port)] = path
	}
	return forwards, nil
}
