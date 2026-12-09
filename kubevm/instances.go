package kubevm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kube-vm/pkg/agentic/egress"
	"kube-vm/pkg/guestconfig"
	"kube-vm/pkg/guestlog"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
)

type instanceRecord struct {
	Version int            `json:"version"`
	Payload map[string]any `json:"boot"`
	Details vmStats        `json:"details"`
}

func uidOnlyPayload(payload map[string]any) bool {
	for key := range payload {
		if key != "uid" {
			return false
		}
	}
	return true
}

func cloneStartPayload(payload map[string]any) (map[string]any, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal(data, &out)
	return out, err
}

func coldStartPayload(cfg vmm.Config, request map[string]any, guest *guestconfig.Config, policy *egress.Policy) (map[string]any, error) {
	boot := cfg.SnapshotConfig
	payload := map[string]any{
		"mem": cfg.MemSize >> 20, "cpu": cfg.NumCPU,
		"memory_balancing":      cfg.MemoryBalancing,
		"nested_virtualization": cfg.NestedVirtualization,
		"firmware":              boot.FirmwarePath, "kernel": boot.KernelPath,
		"initrd": boot.InitrdPath, "iso": boot.ISOPath, "cmdline": boot.Cmdline,
		"serial_console": boot.SerialConsole, "block": boot.BlockSpecs,
		"tap": boot.TapName, "nat": boot.NATMode, "vhost": boot.VhostNet,
		"vsock": boot.VSOCKPort, "vsock-cid": boot.VSOCKCID,
		"network_uid": boot.NetworkUID,
	}
	if boot.UKIPath != "" {
		payload["uki"] = boot.UKIPath
		payload["kernel"], payload["initrd"] = "", ""
	}
	if cfg.MemoryBalancing {
		payload["memory_min"] = cfg.MemoryMin >> 20
	}
	if boot.NetworkInterfaces != nil {
		payload["nics"] = boot.NetworkInterfaces
	}
	for _, key := range []string{"activity_timeout", "activity_disk_timeout", "wake_on_network", "io_uring_block", "io_uring_queue_depth"} {
		if value, ok := request[key]; ok {
			payload[key] = value
		}
	}
	if guest != nil {
		payload["guest_config"] = guest
	}
	if policy != nil {
		payload["egress"] = policy
	}
	for _, key := range []string{"firmware", "kernel", "initrd", "iso", "uki"} {
		if path, ok := payload[key].(string); ok && path != "" {
			resolved, err := persistentBootPath(path)
			if err != nil {
				return nil, err
			}
			payload[key] = resolved
		}
	}
	blocks := make([]string, 0, len(boot.BlockSpecs))
	for _, spec := range boot.BlockSpecs {
		resolved, err := persistentPath(spec)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, resolved)
	}
	payload["block"] = blocks
	// JSON cloning also converts typed NICs and policies to the request's object format.
	return cloneStartPayload(payload)
}

func persistentBootPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	u, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "":
		return filepath.Abs(u.Path)
	case "file":
		u.Path, err = filepath.Abs(u.Path)
		if err != nil {
			return "", err
		}
		return u.String(), nil
	default:
		return path, nil
	}
}

func persistentPath(spec string) (string, error) {
	text, ro := strings.CutSuffix(spec, ":ro")
	u, err := url.Parse(text)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "", "file", "cow":
		path := u.Path
		if path == "" {
			path = u.Opaque
		}
		if path != "" {
			u.Path, err = filepath.Abs(path)
			if err != nil {
				return "", err
			}
			u.Opaque = ""
		}
		query := u.Query()
		if overlay := query.Get("overlay"); overlay != "" {
			overlay, err = filepath.Abs(overlay)
			if err != nil {
				return "", err
			}
			query.Set("overlay", overlay)
			u.RawQuery = query.Encode()
		}
	}
	out := u.String()
	if ro {
		out += ":ro"
	}
	return out, nil
}

func (c *vmController) fullyStopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vm == nil && !c.shuttingDown && c.closeDisks == nil
}

// The registry lock serializes writes with replacement and deletion. Records
// contain SSH keys and guest configuration, so both directory and files are private.
func (s *vmServer) storeInstance(c *vmController) error {
	if s.inventoryDir == "" {
		return nil
	}
	details := c.snapshot(time.Now())
	c.mu.Lock()
	payload, err := cloneStartPayload(c.startPayload)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if len(payload) == 0 {
		return errors.New("missing boot configuration")
	}
	// Disk resizing and activity policy edits must survive a subsequent restart.
	blocks := make([]string, 0, len(details.Block))
	for _, spec := range details.Block {
		spec, err = persistentPath(spec)
		if err != nil {
			return err
		}
		blocks = append(blocks, spec)
	}
	payload["block"] = blocks
	details.Block = blocks
	payload["activity_timeout"] = details.ActivityTimeout
	payload["activity_disk_timeout"] = details.ActivityDiskTimeout
	payload["wake_on_network"] = details.WakeOnNetwork
	data, err := json.Marshal(instanceRecord{Version: 1, Payload: payload, Details: details})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.inventoryDir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(s.inventoryDir, ".instance-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(s.inventoryDir, c.uid+".json")); err != nil {
		return err
	}
	return s.syncInventory()
}

func (s *vmServer) persistController(c *vmController) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vms[c.uid] != c {
		return nil
	}
	return s.storeInstance(c)
}

func (s *vmServer) syncInventory() error {
	dir, err := os.Open(s.inventoryDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *vmServer) removeInstance(uid string) error {
	if s.inventoryDir == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(s.inventoryDir, uid+".json")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return s.syncInventory()
}

func (s *vmServer) loadInstances() error {
	entries, err := os.ReadDir(s.inventoryDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	s.vms = make(map[string]*vmController)
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.inventoryDir, entry.Name()))
		if err != nil {
			return err
		}
		var record instanceRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
		d := record.Details
		if record.Version != 1 || entry.Name() != d.UID+".json" || len(record.Payload) == 0 {
			return fmt.Errorf("invalid VM record %s", entry.Name())
		}
		if err := vmconfig.ValidateStorageUID(d.UID); err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
		c := &vmController{
			uid: d.UID, startPayload: record.Payload, memMiB: d.MemMiB, numCPU: d.NumCPU,
			firmware: d.Firmware, kernel: d.Kernel, uki: d.UKI, initrd: d.Initrd,
			iso: d.ISO, cmdline: d.Cmdline, tap: d.Tap, nat: d.NAT, vhost: d.VhostNet,
			vsockCID: d.VSOCKCID, vsockPort: d.VSOCKPort, block: d.Block,
			sshPrivateKey: d.SSHPrivateKey, sshPublicKey: d.SSHPublicKey, sshUser: d.SSHUser,
			guestConfig: d.GuestConfig, guestConfigPort: d.GuestConfigPort,
			networkInterfaces: d.NetworkInterfaces, lastError: d.LastError,
			activityWakeOnNetwork: d.WakeOnNetwork, initLogs: guestlog.NewBuffer(guestlog.DefaultLimit),
			natSubnet: d.NATSubnet, natGateway: d.NATGateway, natGuestIP: d.NATGuestIP,
		}
		if d.StartedAt != "" {
			c.startedAt, err = time.Parse(time.RFC3339, d.StartedAt)
			if err != nil {
				return fmt.Errorf("%s: invalid start time: %w", entry.Name(), err)
			}
			c.stoppedAt = c.startedAt.Add(time.Duration(d.UptimeSec) * time.Second)
		}
		c.activityTimeout, err = time.ParseDuration(d.ActivityTimeout)
		if err != nil {
			return fmt.Errorf("%s: invalid activity timeout: %w", entry.Name(), err)
		}
		c.activityDiskTimeout, err = time.ParseDuration(d.ActivityDiskTimeout)
		if err != nil {
			return fmt.Errorf("%s: invalid activity disk timeout: %w", entry.Name(), err)
		}
		s.vms[c.uid] = c
	}
	return nil
}
