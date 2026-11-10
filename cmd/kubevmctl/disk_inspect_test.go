package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/pkg/diskimage"
)

func inspectionCLIFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	base, overlay := filepath.Join(dir, "base.img"), filepath.Join(dir, "vm.overlay")
	if err := os.WriteFile(base, make([]byte, 4096), 0o400); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 32+8+4096)
	copy(data, "kubevm-cow-v1")
	binary.LittleEndian.PutUint32(data[16:], 1)
	binary.LittleEndian.PutUint32(data[20:], 4096)
	binary.LittleEndian.PutUint64(data[24:], 4096)
	data[40] = 1
	if err := os.WriteFile(overlay, data, 0o400); err != nil {
		t.Fatal(err)
	}
	return base, overlay
}

func TestDiskInspectCommandRegistered(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"disk", "inspect"})
	if err != nil || cmd.Name() != "inspect" || cmd.Parent().Name() != "disk" {
		t.Fatalf("disk inspect not registered: %v", err)
	}
	for _, flag := range []string{"base", "overlay", "disk", "json", "blocks", "blocks-only", "max-files"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Errorf("missing flag %s", flag)
		}
	}
}

func TestDiskInspectCLIJSONAndText(t *testing.T) {
	base, overlay := inspectionCLIFixture(t)
	for _, jsonOutput := range []bool{false, true} {
		cmd := newDiskCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		args := []string{"inspect", "--base", base, "--overlay", overlay, "--blocks-only", "--blocks"}
		if jsonOutput {
			args = append(args, "--json")
		}
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if jsonOutput {
			var report diskimage.Inspection
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report.Version != 1 || report.Storage.DifferentBytes != 1 || len(report.Storage.Blocks) != 1 || report.Files != nil || len(report.Warnings) == 0 {
				t.Fatalf("unexpected JSON report: %+v", report)
			}
		} else {
			for _, text := range []string{"SHA256:", "Current difference from base: 1 bytes", "FIRST RECORD", "Limitations / warnings:"} {
				if !strings.Contains(out.String(), text) {
					t.Errorf("output missing %q", text)
				}
			}
		}
	}
}

func TestDiskInspectCLIValidation(t *testing.T) {
	base, overlay := inspectionCLIFixture(t)
	for _, args := range [][]string{
		{"inspect"},
		{"inspect", "--base", base},
		{"inspect", "--base", base, "--overlay", overlay, "--max-files", "0"},
		{"inspect", "--base", base, "--overlay", overlay, "unexpected"},
		{"inspect", "--base", base, "--overlay", overlay}, // non-ext4 needs blocks-only
	} {
		cmd := newDiskCmd()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatalf("accepted invalid arguments %v", args)
		}
	}
	cmd := newDiskCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs([]string{"inspect", "--base", base, "--overlay", overlay, "--blocks-only"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

type failingInspectionWriter struct{}

func (failingInspectionWriter) Write([]byte) (int, error) {
	return 0, errors.New("report output failed")
}

func TestDiskInspectionOutputFailure(t *testing.T) {
	if err := printDiskInspection(failingInspectionWriter{}, &diskimage.Inspection{}); err == nil {
		t.Fatal("ignored output error")
	}
}