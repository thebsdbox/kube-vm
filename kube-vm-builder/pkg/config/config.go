// Package config loads operator-owned configuration shared by the independent
// builder, VM daemon, and socket clients.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const DefaultPath = "/etc/kube-vm/config.json"
const DefaultImageDir = "/var/lib/kube-vm/base-disks"
const MaxBytes = 64 << 10

type Config struct {
	KubeVM  VM      `json:"kube_vm"`
	Builder Builder `json:"builder"`
	Layout  *Layout `json:"layout,omitempty"`
}

type Layout struct {
	DataDir    string `json:"data_dir"`
	RuntimeDir string `json:"runtime_dir"`
}

type VM struct {
	Server       *bool   `json:"server"`
	Socket       *string `json:"socket"`
	SwitchSocket *string `json:"switch_socket"`
	WebHost      *string `json:"web_host"`
	WebPort      *int    `json:"web_port"`
	WebToken     *string `json:"web_token"`
	TLSCert      *string `json:"tls_cert"`
	TLSKey       *string `json:"tls_key"`
	VMDir        *string `json:"vm_dir"`
	ImageDir     *string `json:"image_dir"`
	SnapshotDir  *string `json:"snapshot_dir"`
	MemoryKeyDir *string `json:"memory_key_dir,omitempty"`
}

type Builder struct {
	Enabled    *bool   `json:"enabled"`
	Socket     *string `json:"socket"`
	HTTP       *string `json:"http"`
	Token      *string `json:"token"`
	WorkDir    *string `json:"work_dir"`
	SigningKey *string `json:"signing_key"`
	MaxSize    *string `json:"max_size"`
	TLSCert    *string `json:"tls_cert"`
	TLSKey     *string `json:"tls_key"`
}

// ImageDirectories recognizes only the old generated layout, not custom paths.
// Keep its images directory readable without moving or rewriting operator data.
func (c Config) ImageDirectories() (primary, legacy string) {
	if c.KubeVM.ImageDir == nil {
		return DefaultImageDir, ""
	}
	primary = *c.KubeVM.ImageDir
	if c.Layout != nil && filepath.IsAbs(c.Layout.DataDir) &&
		filepath.Clean(c.Layout.DataDir) == c.Layout.DataDir &&
		primary == filepath.Join(c.Layout.DataDir, "images") {
		return filepath.Join(c.Layout.DataDir, "base-disks"), primary
	}
	return primary, ""
}

func (c Config) VMFlags() map[string]any {
	flags := c.KubeVM.Flags()
	if c.KubeVM.ImageDir != nil {
		primary, _ := c.ImageDirectories()
		flags["image-dir"] = &primary
	}
	return flags
}

func (c Config) BuilderFlags() map[string]any {
	flags := c.Builder.Flags()
	primary, _ := c.ImageDirectories()
	flags["image-dir"] = &primary
	return flags
}

func Elevated() bool {
	return elevatedIdentity(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid())
}

func elevatedIdentity(uid, euid, gid, egid int) bool { return uid != euid || gid != egid }

// Load treats only an absent default as optional. Socket clients may also skip
// a verified, inaccessible default; explicit configurations always fail closed.
// Walk using directory descriptors so symlink swaps cannot redirect the read.
func Load(path string, explicit, client bool) (Config, error) {
	var result Config
	if Elevated() && path != DefaultPath {
		return result, errors.New("elevated execution only permits the system configuration")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return result, errors.New("invalid configuration path")
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return result, errors.New("cannot open configuration root")
	}
	defer func() { unix.Close(fd) }()
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, part := range parts[:len(parts)-1] {
		next, e := unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if e != nil {
			if !explicit && errors.Is(e, unix.ENOENT) {
				return result, nil
			}
			if client && !explicit && !Elevated() && errors.Is(e, unix.EACCES) {
				return result, nil
			}
			return result, errors.New("cannot securely open configuration directory")
		}
		unix.Close(fd)
		fd = next
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil || !trustedOwner(st.Uid) || st.Mode&0022 != 0 {
			return result, errors.New("configuration ancestors must be operator/root-owned and not group/world writable")
		}
	}
	name := parts[len(parts)-1]
	var st unix.Stat_t
	if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if !explicit && errors.Is(err, unix.ENOENT) {
			return result, nil
		}
		if client && !explicit && !Elevated() && errors.Is(err, unix.EACCES) {
			return result, nil
		}
		return result, errors.New("cannot inspect configuration file")
	}
	if !safeFile(st) {
		return result, errors.New("configuration must be a regular operator/root-owned 0600 file")
	}
	fileFD, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if client && !explicit && !Elevated() && errors.Is(err, unix.EACCES) {
			return result, nil
		}
		return result, errors.New("cannot read configuration file")
	}
	file := os.NewFile(uintptr(fileFD), "configuration")
	defer file.Close()
	if unix.Fstat(fileFD, &st) != nil || !safeFile(st) {
		return result, errors.New("unsafe configuration file")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil || len(data) > MaxBytes {
		return result, errors.New("cannot read configuration (maximum 64 KiB)")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var parsed *Config
	if decoder.Decode(&parsed) != nil || parsed == nil || decoder.Decode(new(any)) != io.EOF {
		return result, errors.New("configuration must be one JSON object with known fields")
	}
	return *parsed, nil
}

func trustedOwner(uid uint32) bool {
	return uid == 0 || (!Elevated() && uid == uint32(os.Geteuid()))
}

func safeFile(st unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&07777 == 0600 && trustedOwner(st.Uid)
}

// Apply assigns present values only when a corresponding flag was not explicit.
func Apply(changed func(string) bool, set func(string, string) error, values map[string]any) error {
	for name, pointer := range values {
		var value string
		switch p := pointer.(type) {
		case *string:
			if p == nil {
				continue
			}
			value = *p
		case *bool:
			if p == nil {
				continue
			}
			value = strconv.FormatBool(*p)
		case *int:
			if p == nil {
				continue
			}
			value = strconv.Itoa(*p)
		default:
			return fmt.Errorf("unsupported configuration field")
		}
		if !changed(name) {
			if err := set(name, value); err != nil {
				return fmt.Errorf("invalid configuration value for %s", name)
			}
		}
	}
	return nil
}

func (v VM) Flags() map[string]any {
	return map[string]any{"server": v.Server, "socket": v.Socket, "switch-socket": v.SwitchSocket, "web-host": v.WebHost, "web-port": v.WebPort, "web-token": v.WebToken, "tls-cert": v.TLSCert, "tls-key": v.TLSKey, "vm-dir": v.VMDir, "image-dir": v.ImageDir, "snapshot-dir": v.SnapshotDir, "memory-key-dir": v.MemoryKeyDir}
}

func (b Builder) Flags() map[string]any {
	return map[string]any{"socket": b.Socket, "http": b.HTTP, "work-dir": b.WorkDir, "signing-key": b.SigningKey, "max-size": b.MaxSize, "tls-cert": b.TLSCert, "tls-key": b.TLSKey}
}

// ProxySocket enables integration on an explicit socket or enabled=true.
// enabled=false takes precedence over socket discovery.
func (b Builder) ProxySocket(defaultSocket string) string {
	if b.Enabled != nil && !*b.Enabled {
		return ""
	}
	if b.Socket != nil {
		return *b.Socket
	}
	if b.Enabled != nil && *b.Enabled {
		return defaultSocket
	}
	return ""
}
