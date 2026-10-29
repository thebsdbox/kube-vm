package vmconfig

import (
	"crypto/sha256"
	"fmt"
)

// VSockSocketPath is the private host-side endpoint for one VM's vsock bridge.
func VSockSocketPath(controlSocket, uid string) string {
	sum := sha256.Sum256([]byte(uid))
	return fmt.Sprintf("%s.vsock-%x", controlSocket, sum[:8])
}
