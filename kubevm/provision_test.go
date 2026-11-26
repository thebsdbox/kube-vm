package kubevm

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"kube-vm/pkg/diskimage"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
	"kube-vm/vmm"
	"kube-vm/vmnet"
)

func provisionEntries() []diskimage.RequestEntry {
	return []diskimage.RequestEntry{{Path: "/private/token", Data: []byte("secret")}}
}

func TestProvisioningRejectsBeforeStorageChanges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"invalid", map[string]any{"provision": "secret", "base_disk": "base"}},
		{"snapshot", map[string]any{"provision": provisionEntries(), "snapshot": "snapshot", "base_disk": "base"}},
		{"missing disk", map[string]any{"provision": provisionEntries()}},
		{"readonly", map[string]any{"provision": provisionEntries(), "block": []string{"cow:/base?overlay=overlay:ro"}}},
		{"remote", map[string]any{"provision": provisionEntries(), "block": []string{"https://example.com/disk?overlay=overlay"}}},
		{"ambiguous", map[string]any{"provision": provisionEntries(), "block": []string{"cow:/base?overlay=one", "cow:/base?overlay=two"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &vmServer{ctx: context.Background(), provisionDisk: func(string, string, []diskimage.Entry) error {
				t.Fatal("invalid request invoked provisioning")
				return nil
			}}
			if _, err := s.Start("test", tc.payload); err == nil {
				t.Fatal("invalid request accepted")
			} else if strings.Contains(err.Error(), "secret") {
				t.Fatal("error leaked contents")
			}
			if len(s.vms) != 0 || len(s.starting) != 0 {
				t.Fatal("failed request retained UID")
			}
		})
	}
}

func TestProvisioningPreservesDevicesAndCleansOwnedOverlay(t *testing.T) {
	dir := t.TempDir()
	overlay := filepath.Join(dir, "overlay")
	spec, err := vmconfig.EncodeCOWBlockSpec(filepath.Join(dir, "base"), overlay)
	if err != nil {
		t.Fatal(err)
	}
	blocks := []string{"mem:8192", spec, "/installer.iso:ro"}
	payload := map[string]any{"block": blocks}
	entries := []diskimage.Entry{{Path: "/private/token", Mode: 0o600}}
	cleanup, err := prepareProvisioning("test", payload, entries, func(base, destination string, got []diskimage.Entry) error {
		if destination != overlay || !reflect.DeepEqual(got, entries) {
			t.Fatal("incorrect provisioning target or entries")
		}
		return os.WriteFile(destination, []byte("overlay"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(payload["block"], blocks) {
		t.Fatal("other devices changed")
	}
	if _, err := os.Stat(overlay); err != nil {
		t.Fatal("successful provisioning discarded overlay")
	}
	cleanup()
	if _, err := os.Stat(overlay); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cleanup retained owned overlay")
	}
	if err := os.WriteFile(overlay, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareProvisioning("test", payload, entries, diskimage.Provision); err == nil {
		t.Fatal("existing overlay accepted")
	}
	data, _ := os.ReadFile(overlay)
	if string(data) != "existing" {
		t.Fatal("existing overlay changed")
	}
}

func TestProvisioningExplicitCOWRejectsTraversalUID(t *testing.T) {
	for _, uid := range []string{"../escape", "nested/vm", "nested\\vm", ".", ".."} {
		s := &vmServer{ctx: context.Background(), provisionDisk: func(string, string, []diskimage.Entry) error {
			t.Fatal("unsafe UID reached provisioning")
			return nil
		}}
		_, err := s.Start(uid, map[string]any{
			"block": []string{"cow:/base?overlay=overlay"}, "provision": provisionEntries(),
		})
		if err == nil || !strings.Contains(err.Error(), "uid") {
			t.Fatalf("unsafe UID %q accepted: %v", uid, err)
		}
		if len(s.starting) != 0 {
			t.Fatal("unsafe UID was reserved")
		}
	}
}

func TestProvisioningUIDReservation(t *testing.T) {
	s := &vmServer{ctx: context.Background()}
	release, err := s.reserveStart("test")
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Shutdown("test") // Stopping an absent VM cannot erase a pending start.
	if _, err := s.Start("test", map[string]any{"provision": provisionEntries()}); err == nil ||
		!strings.Contains(err.Error(), `VM "test" is already starting`) {
		t.Fatalf("duplicate startup error = %v", err)
	}
	release()
	release, err = s.reserveStart("test")
	if err != nil {
		t.Fatal("failed startup retained reservation")
	}
	release()
}

func TestRemoveStaleVSockSocket(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "kube-vm.sock.vsock-0123")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close() // As if the daemon exited without stopping the VM.
	if err := removeStaleVSockSocket(slog.Default(), stale); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket remains: %v", err)
	}
	if err := removeStaleVSockSocket(slog.Default(), stale); err != nil {
		t.Fatalf("absent socket: %v", err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleVSockSocket(slog.Default(), file); err == nil || !strings.Contains(err.Error(), "is not a socket") {
		t.Fatalf("non-socket error = %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("non-socket path was removed: %v", err)
	}
}

func TestProvisioningAutoStorage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBE_VM_BASE_DISK_DIR", dir)
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(dir, "vms"))
	base := filepath.Join(dir, "base")
	if err := os.WriteFile(base, []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"../escape", ".", "..", "a/b", "a\\b", "a\nb", strings.Repeat("a", 256)} {
		if _, _, _, err := vmconfig.NewProvisioningOverlay(uid, "base"); err == nil {
			t.Fatalf("unsafe UID %q accepted", uid)
		}

	}
	blocked := filepath.Join(dir, "vms", "blocked")
	if err := os.MkdirAll(filepath.Dir(blocked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := vmconfig.NewProvisioningOverlay("blocked", "base"); err == nil ||
		!strings.Contains(err.Error(), "already exists but is not a real directory; remove it or choose another VM uid") {
		t.Fatalf("blocked VM storage error = %v", err)
	}
	payload := map[string]any{"base_disk": "base", "block": []string{"mem:8192"}}
	var overlay string
	cleanup, err := prepareProvisioning("test", payload, []diskimage.Entry{{Path: "/file"}}, func(_, path string, _ []diskimage.Entry) error {
		overlay = path
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("overlay was precreated")
		}
		info, err := os.Stat(filepath.Dir(path))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatal("VM directory is not private")
		}
		return os.WriteFile(path, nil, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := payload["base_disk"]; exists || len(asStringSlice(payload, "block")) != 2 {
		t.Fatal("base disk was not normalized")
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(overlay)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed startup retained empty private directory")
	}
}

func TestProvisioningRelaunchKeepsEarlierOverlay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBE_VM_BASE_DISK_DIR", dir)
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(dir, "vms"))
	if err := os.WriteFile(filepath.Join(dir, "base"), []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := func() (string, func(), error) {
		var overlay string
		payload := map[string]any{"base_disk": "base"}
		cleanup, err := prepareProvisioning("test", payload, []diskimage.Entry{{Path: "/file"}}, func(_, path string, _ []diskimage.Entry) error {
			overlay = path
			return os.WriteFile(path, []byte(path), 0o600)
		})
		if err == nil {
			u, parseErr := url.Parse(asStringSlice(payload, "block")[0])
			if parseErr != nil || u.Query().Get("overlay") != overlay {
				t.Fatal("block does not reference the provisioned overlay")
			}
		}
		return overlay, cleanup, err
	}
	// A successful start keeps its overlay after the VM stops.
	first, _, err := launch()
	if err != nil {
		t.Fatal(err)
	}
	second, cleanup, err := launch()
	if err != nil {
		t.Fatalf("relaunch with the same UID failed: %v", err)
	}
	if second == first || filepath.Dir(second) != filepath.Dir(first) {
		t.Fatalf("relaunch did not get a fresh overlay: %s", second)
	}
	cleanup()
	if data, err := os.ReadFile(first); err != nil || string(data) != first {
		t.Fatal("relaunch changed the earlier overlay")
	}
	if _, err := os.Stat(second); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed relaunch retained its overlay")
	}

	// Automatic CoW may have created the directory earlier in the same start.
	precreated := filepath.Join(dir, "vms", "auto")
	if err := os.Mkdir(precreated, 0o700); err != nil {
		t.Fatal(err)
	}
	cleanup, err = prepareProvisioning("auto", map[string]any{"base_disk": "base"}, []diskimage.Entry{{Path: "/file"}}, func(_, path string, _ []diskimage.Entry) error {
		return os.WriteFile(path, nil, 0o600)
	})
	if err != nil {
		t.Fatalf("existing VM directory rejected: %v", err)
	}
	cleanup()
	if _, err := os.Stat(precreated); err != nil {
		t.Fatal("cleanup removed a directory it did not create")
	}

	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, "vms", "link")); err != nil {
		t.Fatal(err)
	}
	_, err = prepareProvisioning("link", map[string]any{"base_disk": "base"}, []diskimage.Entry{{Path: "/file"}}, func(string, string, []diskimage.Entry) error {
		t.Fatal("symlinked VM directory reached provisioning")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "provisioning storage") {
		t.Fatalf("symlinked VM directory accepted: %v", err)
	}
}

func TestProvisioningStartWithExistingVMStorage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBE_VM_BASE_DISK_DIR", dir)
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(dir, "vms"))
	if err := os.WriteFile(filepath.Join(dir, "base"), []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	earlier := filepath.Join(dir, "vms", "test", "base")
	if err := os.MkdirAll(filepath.Dir(earlier), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(earlier, []byte("earlier run"), 0o600); err != nil {
		t.Fatal(err)
	}
	var provisioned string
	s := &vmServer{ctx: context.Background(), provisionDisk: func(_, overlay string, _ []diskimage.Entry) error {
		provisioned = overlay
		return os.WriteFile(overlay, nil, 0o600)
	}}
	_, err := s.Start("test", map[string]any{
		"base_disk": "base", "provision": provisionEntries(), "auto_cow": true,
		"kernel": filepath.Join(dir, "missing-kernel"),
	})
	if err == nil || strings.Contains(err.Error(), "provisioning") {
		t.Fatalf("expected post-provision configuration failure: %v", err)
	}
	if provisioned == "" || provisioned == earlier {
		t.Fatalf("relaunch did not provision a fresh overlay: %q", provisioned)
	}
	if data, err := os.ReadFile(earlier); err != nil || string(data) != "earlier run" {
		t.Fatal("relaunch changed the earlier overlay")
	}
	if _, err := os.Stat(provisioned); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("configuration failure retained the new overlay")
	}
}

func TestProvisioningConcurrentStartReservesUIDBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	overlay := filepath.Join(dir, "overlay")
	spec, err := vmconfig.EncodeCOWBlockSpec(filepath.Join(dir, "base"), overlay)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	unblock := make(chan struct{})
	finished := make(chan error, 1)
	s := &vmServer{
		ctx: context.Background(),
		provisionDisk: func(_, _ string, _ []diskimage.Entry) error {
			close(entered)
			<-unblock
			return errors.New("secret: must not reach caller")
		},
	}
	payload := map[string]any{"block": []string{spec}, "provision": provisionEntries()}
	go func() {
		_, err := s.Start("test", payload)
		finished <- err
	}()
	<-entered
	_, duplicateErr := s.Start("test", payload)
	close(unblock)
	firstErr := <-finished
	if duplicateErr == nil || !strings.Contains(duplicateErr.Error(), "uid") {
		t.Fatalf("duplicate request was not rejected by UID reservation: %v", duplicateErr)
	}
	if firstErr == nil || strings.Contains(firstErr.Error(), "secret") {
		t.Fatalf("provisioning error leaked contents: %v", firstErr)
	}
	if len(s.starting) != 0 {
		t.Fatal("failed provisioning retained reservation")
	}
}

func TestProvisioningRealExt4BuildFailureCleanup(t *testing.T) {
	mkfs, err := exec.LookPath("mkfs.ext4")
	if err != nil {
		t.Skip("mkfs.ext4 not available")
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	file, err := os.Create(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	command := exec.Command(mkfs, "-q", "-F", "-E", "lazy_itable_init=0,lazy_journal_init=0", base)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("mkfs.ext4: %v: %s", err, output)
	}
	before, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBE_VM_BASE_DISK_DIR", dir)
	t.Setenv("KUBE_VM_VM_DIR", filepath.Join(dir, "vms"))
	s := &vmServer{ctx: context.Background()}
	_, err = s.Start("test", map[string]any{
		"base_disk": "base", "provision": provisionEntries(),
		"kernel": filepath.Join(dir, "missing-kernel"),
	})
	if err == nil || strings.Contains(err.Error(), "provisioning") {
		t.Fatalf("expected post-provision configuration failure: %v", err)
	}
	after, _ := os.ReadFile(base)
	if !bytes.Equal(before, after) {
		t.Fatal("base image was modified")
	}
	if _, err := os.Stat(filepath.Join(dir, "vms", "test")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("configuration failure retained overlay")
	}
	if len(s.vms) != 0 || len(s.starting) != 0 {
		t.Fatal("configuration failure retained VM state")
	}
}

func TestProvisioningClosesStartupDiskHandlesBeforeOverlayCleanup(t *testing.T) {
	for _, failBuild := range []bool{true, false} {
		name := "successful build followed by VMM failure"
		if failBuild {
			name = "build failure after disk opened"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base := filepath.Join(dir, "base")
			overlay := filepath.Join(dir, "overlay")
			kernel := filepath.Join(dir, "kernel")
			if err := os.WriteFile(base, make([]byte, 8192), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(kernel, []byte("loader validation happens in VMM"), 0o600); err != nil {
				t.Fatal(err)
			}
			spec, err := vmconfig.EncodeCOWBlockSpec(base, overlay)
			if err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{"block": []string{spec}}
			cleanupOverlay, err := prepareProvisioning("test", payload, []diskimage.Entry{{Path: "/token"}}, func(base, overlay string, _ []diskimage.Entry) error {
				baseFile, err := os.Open(base)
				if err != nil {
					return err
				}
				defer baseFile.Close()
				overlayFile, err := os.OpenFile(overlay, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return err
				}
				defer overlayFile.Close()
				storage, err := virtio.OpenCOWStorage(&virtio.FileStorage{File: baseFile}, overlayFile)
				if err != nil {
					return err
				}
				if _, err := storage.WriteAt([]byte("secret"), 512); err != nil {
					return err
				}
				return storage.Sync()
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanupOverlay()
			opts := vmconfig.Options{KernelPath: kernel, BlockSpecs: asStringSlice(payload, "block")}
			if failBuild {
				opts.ISOPath = filepath.Join(dir, "missing.iso")
			}
			var captured *virtio.COWStorage
			_, _, closeDisks, buildErr := buildStartConfig(opts, true, func(opts vmconfig.Options) (vmm.Config, vmnet.Config, error) {
				info, err := os.Stat(overlay)
				if err != nil || info.Mode().Perm() != 0o600 || info.Size() == 0 {
					t.Fatal("private synced overlay is not present before Build")
				}
				record := opts.OnBlockDevice
				opts.OnBlockDevice = func(device *virtio.BlockDevice) {
					record(device)
					if storage, ok := device.Storage.(*virtio.COWStorage); ok {
						captured = storage
						data := make([]byte, 6)
						if _, err := storage.ReadAt(data, 512); err != nil || string(data) != "secret" {
							t.Fatal("Build did not receive synced provisioned contents")
						}
					}
				}
				return vmconfig.Build(opts)
			})
			if failBuild != (buildErr != nil) || captured == nil {
				t.Fatalf("unexpected configuration result: %v", buildErr)
			}
			if !failBuild {
				if _, err := captured.Overlay.Stat(); err != nil {
					t.Fatal("successful Build closed live disk")
				}
				closeDisks() // Startup's deferred cleanup when VMM creation fails.
			}
			if _, err := captured.Overlay.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatal("startup failure retained overlay handle")
			}
			if _, err := captured.Base.(*virtio.FileStorage).File.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatal("startup failure retained base handle")
			}
			if _, err := os.Stat(overlay); err != nil {
				t.Fatal("disk handles were not closed before overlay cleanup")
			}
		})
	}
}

func TestProvisioningRuntimeFailurePreservesOverlay(t *testing.T) {
	overlay := filepath.Join(t.TempDir(), "overlay")
	file, err := os.OpenFile(overlay, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write([]byte("persistent guest data")); err != nil {
		t.Fatal(err)
	}
	controller := &vmController{uid: "test", closeDisks: func() { _ = file.Close() }}
	controller.finishRun(errors.New("unexpected runtime failure"))
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("runtime termination retained disk handles")
	}
	data, err := os.ReadFile(overlay)
	if err != nil || string(data) != "persistent guest data" {
		t.Fatalf("runtime failure removed persistent overlay: %v", err)
	}
}

func TestProvisioningConcurrentShutdownClosesDisksAfterVMMDrain(t *testing.T) {
	var diskClosed atomic.Bool
	controller := &vmController{
		uid: "test", vm: &vmm.VM{},
		closeDisks: func() { diskClosed.Store(true) },
	}
	draining := make(chan struct{})
	drained := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- controller.shutdown(func(*vmm.VM) error {
			close(draining)
			<-drained
			if diskClosed.Load() {
				t.Error("disk closed before VMM drained")
			}
			return nil
		})
	}()
	<-draining
	controller.finishRun(context.Canceled) // Races the actual external shutdown.
	closedBeforeDrain := diskClosed.Load()
	close(drained)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if closedBeforeDrain {
		t.Fatal("concurrent early-return shutdown closed active disks")
	}
	if !diskClosed.Load() {
		t.Fatal("actual shutdown did not close disks after draining")
	}
}

func TestProvisioningNotSavedOrReturnedAsDefaults(t *testing.T) {
	dir := t.TempDir()
	s := &vmServer{
		configsPath:  filepath.Join(dir, "saved.json"),
		defaultStart: map[string]any{"mem": 128, "provision": provisionEntries()},
	}
	if _, err := s.saveConfig(map[string]any{"name": "secret", "payload": map[string]any{"provision": provisionEntries()}}); err == nil {
		t.Fatal("provisioning config persisted")
	}
	if _, ok := s.defaultStartPayload()["provision"]; ok {
		t.Fatal("default payload exposes provisioning")
	}
	payload := s.defaultConfigs()[0]["payload"].(map[string]any)
	if _, ok := payload["provision"]; ok {
		t.Fatal("default config exposes provisioning")
	}
	if err := os.WriteFile(s.configsPath, []byte(`[{"name":"old","payload":{"provision":[{"data":"c2VjcmV0"}],"mem":128}}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.loadSavedConfigs()[0]["payload"].(map[string]any)["provision"]; ok {
		t.Fatal("saved config exposes provisioning")
	}
}
