package kubevm

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/pkg/agentic/egress"
	"kube-vm/pkg/guestconfig"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
)

func TestInstanceInventorySurvivesRestartAndDeletion(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBE_VM_VM_DIR", dir)
	c := &vmController{
		uid: "guest", memMiB: 128, numCPU: 2, kernel: "/missing/kernel",
		block: []string{"/base.img:ro"}, sshPrivateKey: "private", sshPublicKey: "public", sshUser: "user",
		activityTimeout: time.Minute, activityDiskTimeout: 2 * time.Minute, activityWakeOnNetwork: true,
		startPayload: map[string]any{"kernel": "/missing/kernel", "mem": 128, "cpu": 2},
		vm:           &vmm.VM{},
	}
	s := &vmServer{inventoryDir: dir, vms: map[string]*vmController{c.uid: c}}
	if err := s.storeInstance(c); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "guest.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("inventory permissions: %v, %v", info, err)
	}
	reloaded := &vmServer{ctx: context.Background(), inventoryDir: dir}
	if err := reloaded.loadInstances(); err != nil {
		t.Fatal(err)
	}
	details, err := reloaded.Examine("guest")
	if err != nil || details.State != "stopped" || details.SSHPrivateKey != "private" ||
		details.MemMiB != 128 || details.NumCPU != 2 || details.ActivityTimeout != "1m0s" ||
		!reflect.DeepEqual(details.Block, c.block) {
		t.Fatalf("recovered details: %+v, %v", details, err)
	}
	old := reloaded.vms["guest"]
	if _, err := reloaded.Start("guest", nil); err == nil || !strings.Contains(err.Error(), "/missing/kernel") {
		t.Fatalf("restart should try saved kernel: %v", err)
	}
	if reloaded.vms["guest"] != old || reloaded.starting["guest"] {
		t.Fatal("failed restart replaced the instance or leaked reservation")
	}
	if err := reloaded.Delete("guest"); err != nil {
		t.Fatal(err)
	}
	again := &vmServer{inventoryDir: dir}
	if err := again.loadInstances(); err != nil || len(again.List()) != 0 {
		t.Fatalf("deleted VM returned after reload: %v, %v", again.List(), err)
	}
}

func TestColdStartKeepsResolvedDisksAndPolicies(t *testing.T) {
	cfg := vmm.Config{
		MemSize: 256 << 20, NumCPU: 2, MemoryBalancing: true, MemoryMin: 64 << 20,
		NestedVirtualization: true,
		SnapshotConfig: vmm.SnapshotConfig{
			UKIPath: "boot.efi", KernelPath: "extracted-kernel", InitrdPath: "extracted-initrd",
			BlockSpecs: []string{"cow:base.img?overlay=guest.overlay&size=1073741824"},
			NetworkUID: "network-id", NetworkInterfaces: []virtio.NetworkConfig{{NAT: true, MAC: "02:00:00:00:00:01", Switch: true}},
			VSOCKCID: 42, VSOCKPort: 1024,
		},
	}
	request := map[string]any{
		"snapshot": "checkpoint", "provision": "one-shot", "ssh_access": "one-shot",
		"base_disk": "base.img", "auto_cow": true, "disk_size": "1G",
		"io_uring_block": true, "io_uring_queue_depth": 8,
	}
	payload, err := coldStartPayload(cfg, request, &guestconfig.Config{Hostname: "guest"}, &egress.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"snapshot", "provision", "ssh_access", "base_disk", "auto_cow", "disk_size"} {
		if _, exists := payload[key]; exists {
			t.Fatalf("restart repeats one-shot option %s", key)
		}
	}
	if payload["kernel"] != "" || payload["initrd"] != "" || !filepath.IsAbs(payload["uki"].(string)) {
		t.Fatalf("invalid UKI restart: %v", payload)
	}
	block := asStringSlice(payload, "block")[0]
	if !strings.Contains(block, "guest.overlay") || !strings.Contains(block, "size=1073741824") ||
		payload["network_uid"] != "network-id" || asInt(payload, "memory_min", 0) != 64 {
		t.Fatalf("restart changed resolved hardware/storage: %v", payload)
	}
	nics, err := networkInterfaces(payload)
	if err != nil || len(nics) != 1 || nics[0].MAC != "02:00:00:00:00:01" || !nics[0].Switch {
		t.Fatalf("restart lost NIC identity: %v, %v", nics, err)
	}
	if _, err := parseEgressPolicy(payload); err != nil {
		t.Fatal(err)
	}
}

func TestRestartRejectsUnknownAndUnfinishedVMs(t *testing.T) {
	s := &vmServer{ctx: context.Background()}
	if _, err := s.Start("missing", nil); err == nil || !strings.Contains(err.Error(), "unknown uid") {
		t.Fatalf("unknown VM restart: %v", err)
	}
	s.vms = map[string]*vmController{"guest": {uid: "guest", closeDisks: func() {}}}
	if _, err := s.Start("guest", nil); err == nil {
		t.Fatal("restart admitted VM with open disk handles")
	}
	s.vms["guest"] = &vmController{uid: "guest", runDone: make(chan struct{})}
	if _, err := s.Start("guest", nil); err == nil || !strings.Contains(err.Error(), "still stopping") {
		t.Fatalf("restart admitted unfinished teardown: %v", err)
	}
}

func TestColdStartBootPathPreservesLiteralCharacters(t *testing.T) {
	firmware := filepath.Join(t.TempDir(), "firmware ?# %.bin")
	if err := os.WriteFile(firmware, []byte{0xf4}, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := vmconfig.Build(vmconfig.Options{FirmwarePath: firmware, MemMiB: 128, NumCPU: 1})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := coldStartPayload(cfg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := vmconfig.Build(vmconfig.Options{
		FirmwarePath: asString(payload, "firmware", ""), MemMiB: 128, NumCPU: 1,
	}); err != nil {
		t.Fatalf("cold boot changed the firmware filename: %v", err)
	}
}

func TestResizedDiskAndActivityPolicySurviveReload(t *testing.T) {
	c := &vmController{
		uid: "guest", block: resizeTestBlocks(t, "guest"), vm: &vmm.VM{},
		startPayload: map[string]any{"kernel": "/kernel", "mem": 128},
	}
	s := &vmServer{inventoryDir: t.TempDir(), vms: map[string]*vmController{"guest": c}}
	if err := s.SetActivityOptions("guest", control.ActivityOptions{
		Timeout: time.Minute, DiskTimeout: 2 * time.Minute, WakeOnNetwork: true,
	}); err != nil {
		t.Fatal(err)
	}
	c.vm = nil
	if _, err := s.ResizeDisk("guest", -1, 4<<20); err != nil {
		t.Fatal(err)
	}
	reloaded := &vmServer{inventoryDir: s.inventoryDir}
	if err := reloaded.loadInstances(); err != nil {
		t.Fatal(err)
	}
	recovered := reloaded.vms["guest"]
	if recovered.activityTimeout != time.Minute || recovered.activityDiskTimeout != 2*time.Minute ||
		!recovered.activityWakeOnNetwork {
		t.Fatal("activity policy did not survive reload")
	}
	if size, err := vmconfig.BlockSpecSize(asStringSlice(recovered.startPayload, "block")[1]); err != nil || size != 4<<20 {
		t.Fatalf("resized disk boot metadata: size=%d err=%v", size, err)
	}
}
