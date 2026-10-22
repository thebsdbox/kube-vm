package imageauth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

const privilegedPolicyPath = "/etc/kube-vm/image-policy.json"

// Each component is opened relative to the already validated directory handle.
// Neither caller-controlled environment nor symlinked/writable ancestors can
// replace the privileged policy.
func loadPrivilegedPolicy() (Policy, error) {
	root, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return Policy{}, err
	}
	current := os.NewFile(uintptr(root), "/")
	defer func() { current.Close() }()
	if err := protectedRootFile(current, true); err != nil {
		return Policy{}, err
	}
	for _, component := range []string{"etc", "kube-vm", "image-policy.json"} {
		directory := component != "image-policy.json"
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if directory {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(int(current.Fd()), component, flags, 0)
		if err != nil {
			return Policy{}, fmt.Errorf("setuid/setgid requires protected %s: %w", privilegedPolicyPath, err)
		}
		next := os.NewFile(uintptr(fd), component)
		current.Close()
		current = next
		if err := protectedRootFile(current, directory); err != nil {
			return Policy{}, err
		}
	}
	return decodePrivilegedPolicy(current)
}

func protectedRootFile(f *os.File, directory bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	kind := uint32(unix.S_IFREG)
	if directory {
		kind = unix.S_IFDIR
	}
	if st.Uid != 0 || st.Mode&0022 != 0 || st.Mode&unix.S_IFMT != kind {
		return fmt.Errorf("%s and its directories must be root-owned, not group/world writable, and not symlinks", privilegedPolicyPath)
	}
	return nil
}

func decodePrivilegedPolicy(r io.Reader) (Policy, error) {
	p := Policy{MaxBytes: 64 << 30}
	b, err := io.ReadAll(io.LimitReader(r, 16385))
	if err != nil {
		return p, err
	}
	if len(b) > 16384 {
		return p, fmt.Errorf("privileged image policy exceeds 16 KiB")
	}
	// Reject duplicate fields as well as unknown fields and trailing documents.
	d := json.NewDecoder(bytes.NewReader(b))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return p, fmt.Errorf("privileged image policy must be an object")
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return p, err
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return p, fmt.Errorf("duplicate image policy field")
		}
		seen[name] = true
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return p, err
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return p, fmt.Errorf("null image policy field")
		}
	}
	var config struct {
		Required       *bool    `json:"required"`
		TrustedKeys    []string `json:"trusted_keys"`
		MaxBytes       *int64   `json:"max_bytes"`
		AllowSnapshots bool     `json:"allow_unsigned_snapshots"`
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&config); err != nil {
		return p, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return p, fmt.Errorf("trailing privileged image policy data")
	}
	if config.Required == nil {
		return p, fmt.Errorf("privileged image policy must explicitly set required")
	}
	p.Required, p.AllowSnapshots = *config.Required, config.AllowSnapshots
	if config.MaxBytes != nil {
		if *config.MaxBytes <= 0 || *config.MaxBytes == int64(^uint64(0)>>1) {
			return p, fmt.Errorf("invalid privileged max_bytes")
		}
		p.MaxBytes = *config.MaxBytes
	}
	if len(config.TrustedKeys) > 32 {
		return p, fmt.Errorf("at most 32 trusted image keys")
	}
	for _, encoded := range config.TrustedKeys {
		key, err := hex.DecodeString(encoded)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return p, fmt.Errorf("invalid privileged trusted public key")
		}
		p.TrustedKeys = append(p.TrustedKeys, ed25519.PublicKey(key))
	}
	if p.Required && len(p.TrustedKeys) == 0 {
		return p, fmt.Errorf("required privileged policy has no trusted keys")
	}
	return p, nil
}
