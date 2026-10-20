package diskimage

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/diskfs/go-diskfs/filesystem/ext4"
	"golang.org/x/crypto/ssh"
)

// SSHAccess opts a single boot into installing the VM's public SSH key.
// The account is always resolved from the guest's /etc/passwd, never the host.
type SSHAccess struct {
	User string `json:"user,omitempty"`
	Home string `json:"home,omitempty"`
}

// ParseSSHAccess validates a one-shot SSH request without echoing its contents.
// A nil value means that SSH provisioning was not requested.
func ParseSSHAccess(value any) (*SSHAccess, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 8192 {
		return nil, errors.New("invalid ssh_access request")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("ssh_access must be an object")
	}
	var access SSHAccess
	for name, raw := range fields {
		var value string
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
			return nil, errors.New("ssh_access fields must be strings")
		}
		switch name {
		case "user":
			access.User = value
		case "home":
			access.Home = value
		default:
			return nil, errors.New("unknown ssh_access field")
		}
	}
	if err := validateSSHAccess(access); err != nil {
		return nil, err
	}
	return &access, nil
}

func validSSHUser(user string) bool {
	if len(user) == 0 || len(user) > 256 || user[0] == '-' {
		return false
	}
	for i, c := range user {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '$' && i == len(user)-1 {
			continue
		}
		return false
	}
	return true
}

func validateSSHAccess(access SSHAccess) error {
	if access.User == "" && access.Home == "" {
		return errors.New("ssh_access requires a user or home")
	}
	if access.User != "" && !validSSHUser(access.User) {
		return errors.New("invalid ssh_access user")
	}
	if access.Home != "" {
		if err := validateEntry(Entry{Path: access.Home}); err != nil || strings.ContainsAny(access.Home, "\r\n") {
			return errors.New("ssh_access home must be an absolute canonical non-root guest path")
		}
	}
	return nil
}

type sshAccount struct {
	user, home string
	uid, gid   int
}

// ProvisionWithSSH resolves a guest account and appends only the public key to
// its authorized_keys in a new private overlay. Ordinary entries remain create-only.
func ProvisionWithSSH(basePath, overlayPath string, entries []Entry, access SSHAccess, publicKey string) (username string, err error) {
	if err := validateSSHAccess(access); err != nil {
		return "", err
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(publicKey))
	if err != nil || len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return "", errors.New("invalid SSH public key")
	}
	public := ssh.MarshalAuthorizedKey(key)
	err = provision(basePath, overlayPath, entries, func(filesystem *ext4.FileSystem, layout ext4Layout) (func() error, error) {
		account, err := resolveSSHAccount(filesystem, access, layout)
		if err != nil {
			return nil, err
		}
		home := strings.TrimPrefix(account.home, "/")
		directory, target := path.Join(home, ".ssh"), path.Join(home, ".ssh/authorized_keys")
		for _, entry := range entries {
			if entry.Path == account.home || strings.HasPrefix(account.home, entry.Path+"/") ||
				entry.Path == "/"+directory || strings.HasPrefix(entry.Path, "/"+directory+"/") {
				return nil, errors.New("provision entry conflicts with SSH paths")
			}
		}
		if _, err := inspectSSHPath(filesystem, target); err != nil {
			return nil, err
		}
		for _, name := range []string{home, directory, target} {
			exists, err := inspectSSHPath(filesystem, name)
			if err != nil {
				return nil, err
			}
			if !exists {
				continue
			}
			info, err := filesystem.Stat(name)
			if err != nil {
				return nil, errors.New("cannot inspect guest SSH target")
			}
			stat, ok := info.Sys().(*ext4.StatT)
			if !ok || stat.Flags.Immutable || stat.Flags.AppendOnly ||
				info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
				return nil, errors.New("cannot modify protected guest SSH target")
			}
			if name == target && (!info.Mode().IsRegular() || stat.Nlink != 1 ||
				stat.Blocks*512 != uint64((info.Size()+layout.blockSize-1)/layout.blockSize*layout.blockSize) ||
				stat.Flags.Compressed || stat.Flags.Encrypted || stat.Flags.InlineData) {
				return nil, errors.New("cannot safely append to guest authorized_keys inode")
			}
			if err := checkDirectoryMetadata(filesystem, name, layout); err != nil {
				return nil, errors.New("cannot modify guest SSH target with extended attributes")
			}
		}
		existing, err := readSSHFile(filesystem, target, MaxProvisionBytes, layout)
		if err != nil {
			return nil, err
		}
		appendData := public
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			appendData = append([]byte{'\n'}, public...)
		}
		total := len(existing) + len(appendData)
		for _, entry := range entries {
			total += len(entry.Data)
		}
		if len(entries)+3 > MaxProvisionEntries || total > MaxProvisionBytes {
			return nil, errors.New("combined SSH and file provisioning exceeds limits")
		}
		username = account.user
		return func() error {
			// New ancestors belong to root, not to the guest account. Existing
			// ancestors are left untouched; only the selected home is hardened.
			if err := ensureSSHDirectories(filesystem, home, layout); err != nil {
				return err
			}
			for _, name := range []string{home, directory} {
				if err := inject(filesystem, Entry{Path: "/" + name, Directory: true, Mode: 0o700, UID: account.uid, GID: account.gid}, layout); err != nil {
					return err
				}
			}
			if existing == nil {
				return inject(filesystem, Entry{Path: "/" + target, Data: appendData, Mode: 0o600, UID: account.uid, GID: account.gid}, layout)
			}
			file, err := filesystem.OpenFile(target, os.O_RDWR)
			if err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekEnd); err != nil {
				_ = file.Close()
				return err
			}
			n, writeErr := file.Write(appendData)
			if writeErr == nil && n != len(appendData) {
				writeErr = io.ErrShortWrite
			}
			if err := errors.Join(writeErr, file.Close()); err != nil {
				return err
			}
			if err := filesystem.Chown(target, account.uid, account.gid); err != nil {
				return err
			}
			return filesystem.Chmod(target, 0o600)
		}, nil
	})
	if err != nil {
		return "", err
	}
	return username, nil
}

// inspectSSHPath walks directory entries rather than Stat, which follows symlinks.
func inspectSSHPath(filesystem *ext4.FileSystem, name string) (bool, error) {
	current := ""
	components := strings.Split(name, "/")
	for i, component := range components {
		current = path.Join(current, component)
		entry, err := lookup(filesystem, current)
		if err != nil {
			return false, errors.New("cannot inspect guest SSH path")
		}
		if entry == nil {
			return false, nil
		}
		if entry.Type()&os.ModeSymlink != 0 || i < len(components)-1 && !entry.IsDir() {
			return false, errors.New("guest SSH paths must not contain symlinks or non-directory parents")
		}
		if i == len(components)-1 && !entry.Type().IsRegular() && !entry.IsDir() {
			return false, errors.New("guest SSH target must be a regular file or directory")
		}
	}
	return true, nil
}

func readSSHFile(filesystem *ext4.FileSystem, name string, limit int64, layout ext4Layout) ([]byte, error) {
	exists, err := inspectSSHPath(filesystem, name)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	info, err := filesystem.Stat(name)
	if err != nil {
		return nil, errors.New("cannot inspect guest SSH file")
	}
	stat, ok := info.Sys().(*ext4.StatT)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || info.Size() < 0 || info.Size() > limit {
		return nil, errors.New("guest SSH file must be a bounded regular file with one link")
	}
	raw, err := readExt4Inode(layout, stat.Ino)
	if err != nil {
		return nil, errors.New("cannot inspect guest SSH file extents")
	}
	if err := checkSSHFileExtents(raw, info.Size(), layout.blockSize); err != nil {
		return nil, err
	}
	file, err := filesystem.OpenFile(name, os.O_RDONLY)
	if err != nil {
		return nil, errors.New("cannot read guest SSH file")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	if err := errors.Join(readErr, file.Close()); err != nil || int64(len(data)) > limit {
		return nil, errors.New("cannot read bounded guest SSH file")
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

// go-diskfs does not mask the unwritten bit from extent lengths. Only accept
// initialized, contiguous leaf extents before either reading or appending.
// Deeper trees are deliberately unsupported rather than following unchecked
// extent indexes through the dependency's parser.
func checkSSHFileExtents(raw []byte, size, blockSize int64) error {
	if len(raw) < 100 || binary.LittleEndian.Uint32(raw[32:])&0x80000 == 0 ||
		binary.LittleEndian.Uint16(raw[40:]) != 0xf30a ||
		binary.LittleEndian.Uint16(raw[46:]) != 0 {
		return errors.New("guest SSH files require a supported leaf extent layout")
	}
	count := binary.LittleEndian.Uint16(raw[42:])
	maximum := binary.LittleEndian.Uint16(raw[44:])
	if maximum == 0 || maximum > 4 || count > maximum {
		return errors.New("invalid guest SSH file extent header")
	}
	var blocks uint64
	for i := uint16(0); i < count; i++ {
		extent := raw[52+int(i)*12:]
		length := binary.LittleEndian.Uint16(extent[4:])
		// 32768 is an initialized extent; larger values carry the unwritten
		// flag. Neither form can fit within our bounded SSH files.
		if length == 0 || length > 32768 || uint64(binary.LittleEndian.Uint32(extent)) != blocks {
			return errors.New("guest SSH files must not contain unwritten or sparse extents")
		}
		blocks += uint64(length)
	}
	if blocks != uint64((size+blockSize-1)/blockSize) {
		return errors.New("guest SSH file extents must match its logical size")
	}
	return nil
}

func resolveSSHAccount(filesystem *ext4.FileSystem, access SSHAccess, layout ext4Layout) (sshAccount, error) {
	var result sshAccount
	if _, err := inspectSSHPath(filesystem, "etc/passwd"); err != nil {
		return result, err
	}
	data, err := readSSHFile(filesystem, "etc/passwd", MaxProvisionBytes, layout)
	if err != nil || data == nil {
		return result, errors.New("cannot read guest account database")
	}
	matches := 0
	users := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 7 || !validSSHUser(fields[0]) || users[fields[0]] {
			return result, errors.New("malformed guest account database")
		}
		users[fields[0]] = true
		uid, uidErr := strconv.ParseUint(fields[2], 10, 32)
		gid, gidErr := strconv.ParseUint(fields[3], 10, 32)
		if uidErr != nil || gidErr != nil {
			return result, errors.New("malformed guest account ownership")
		}
		if access.User != "" && fields[0] != access.User || access.User == "" && fields[5] != access.Home {
			continue
		}
		if access.Home != "" && fields[5] != access.Home {
			return result, errors.New("SSH user and home do not match guest account")
		}
		if err := validateSSHAccess(SSHAccess{Home: fields[5]}); err != nil {
			return result, errors.New("guest account has an unsafe home")
		}
		if uid > uint64(^uint(0)>>1) || gid > uint64(^uint(0)>>1) {
			return result, errors.New("guest account ownership exceeds the supported integer range")
		}
		result = sshAccount{fields[0], fields[5], int(uid), int(gid)}
		matches++
	}
	if matches != 1 {
		return result, errors.New("SSH target must resolve to exactly one guest account")
	}
	return result, nil
}

func ensureSSHDirectories(filesystem *ext4.FileSystem, name string, layout ext4Layout) error {
	current := ""
	for _, component := range strings.Split(name, "/") {
		current = path.Join(current, component)
		existing, err := lookup(filesystem, current)
		if err != nil {
			return err
		}
		if existing != nil {
			if !existing.IsDir() || existing.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("unsafe guest SSH directory")
			}
			continue
		}
		if err := inject(filesystem, Entry{Path: "/" + current, Directory: true, Mode: 0o755}, layout); err != nil {
			return err
		}
	}
	return nil
}
