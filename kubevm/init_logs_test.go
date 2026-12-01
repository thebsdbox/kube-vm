package kubevm

import (
	"strings"
	"testing"

	"kube-vm/control"
	"kube-vm/pkg/guestlog"
)

var _ control.InitLogHandler = (*vmServer)(nil)

func TestInitLogsReadsPerVMBuffer(t *testing.T) {
	logs := guestlog.NewBuffer(0)
	logs.SetPort(1025)
	logs.AddLine([]byte(`{"level":"ERROR","msg":"mount /proc failed","stage":"pid1"}`), false)
	logs.AddLine([]byte(`{"level":"ERROR","msg":"switch_root failed"}`), false)
	s := &vmServer{vms: map[string]*vmController{
		"guest": {uid: "guest", initLogs: logs},
		"plain": {uid: "plain"},
	}}

	snap, err := s.InitLogs("guest", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Enabled || snap.Port != 1025 || snap.Next != 2 || len(snap.Entries) != 2 || snap.Entries[0].Attrs["stage"] != "pid1" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap, err := s.InitLogs("guest", 1); err != nil || len(snap.Entries) != 1 || snap.Entries[0].Message != "switch_root failed" {
		t.Fatalf("after 1 = %+v, %v", snap, err)
	}
	if snap, err := s.InitLogs("plain", 0); err != nil || snap.Enabled || len(snap.Entries) != 0 {
		t.Fatalf("VM without a log channel = %+v, %v", snap, err)
	}
	if _, err := s.InitLogs("missing", 0); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown VM: %v", err)
	}
}
