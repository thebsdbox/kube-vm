//go:build !linux || (!amd64 && !arm64)

package virtio

import (
	"fmt"
	"os"
)

func newBlockRing(_ *os.File, _ int) (blockRing, error) {
	return nil, fmt.Errorf("io_uring unavailable on this platform")
}
