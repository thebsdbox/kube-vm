package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/pkg/guestlog"
)

func initLogsFixture(entries ...guestlog.Entry) *guestlog.Snapshot {
	next := uint64(0)
	if len(entries) > 0 {
		next = entries[len(entries)-1].Seq
	}
	return &guestlog.Snapshot{Enabled: true, Port: 1025, Started: time.Unix(100, 0).UTC(), Next: next, Entries: entries}
}

func TestInitLogsCommandPrintsRecords(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	uid = ""
	var payloads []map[string]any
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm-123"}}}, nil
		}
		if action != "init-logs" {
			t.Fatalf("unexpected action %s", action)
		}
		payloads = append(payloads, payload)
		logs := initLogsFixture(
			guestlog.Entry{Seq: 1, Time: "2026-12-01T10:00:01Z", Level: "ERROR", Message: "mount failed\nsecond line", Attrs: map[string]string{"stage": "pid1", "error": "no such device"}},
			guestlog.Entry{Seq: 2, Received: time.Date(2026, 12, 1, 10, 0, 2, 0, time.UTC), Level: "WARN", Message: "esc \x1b[31mred\u202e", Truncated: true},
		)
		logs.Dropped = 3
		return control.Response{OK: true, UID: "vm-123", InitLogs: logs}, nil
	}
	var out, errOut bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"init-logs", "vm-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 1 || payloads[0]["uid"] != "vm-123" || payloads[0]["after"] != uint64(0) {
		t.Fatalf("payloads = %v", payloads)
	}
	want := "2026-12-01T10:00:01Z ERROR mount failed\n    second line error=\"no such device\" stage=pid1\n" +
		"2026-12-01T10:00:02Z WARN esc \uFFFD[31mred\uFFFD (truncated)\n"
	if got := out.String(); got != want {
		t.Fatalf("output:\n%q\nwant:\n%q", got, want)
	}
	if !strings.Contains(errOut.String(), "3 older records were discarded") {
		t.Fatalf("stderr = %q", errOut.String())
	}

	out.Reset()
	cmd = newRootCmd()
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"init-logs", "--uid", "vm", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var snapshot guestlog.Snapshot
	if err := json.Unmarshal(out.Bytes(), &snapshot); err != nil || len(snapshot.Entries) != 2 || snapshot.Port != 1025 {
		t.Fatalf("json = %s (%v)", out.String(), err)
	}
}

func TestInitLogsCommandFollowsCursorAndRestarts(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	uid = ""
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var afters []uint64
	calls := 0
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
		}
		after := payload["after"].(uint64)
		afters = append(afters, after)
		calls++
		var logs *guestlog.Snapshot
		switch calls {
		case 1:
			logs = initLogsFixture(guestlog.Entry{Seq: 1, Time: "t1", Level: "ERROR", Message: "one"})
		case 2:
			logs = initLogsFixture(guestlog.Entry{Seq: 2, Time: "t2", Level: "ERROR", Message: "two"})
		case 3:
			// New boot: buffer identity changes and the stale cursor is ignored.
			logs = initLogsFixture(guestlog.Entry{Seq: 1, Time: "t3", Level: "ERROR", Message: "stale"})
			logs.Started = time.Unix(200, 0).UTC()
		default:
			logs = initLogsFixture(guestlog.Entry{Seq: 1, Time: "t3", Level: "ERROR", Message: "rebooted"})
			logs.Started = time.Unix(200, 0).UTC()
			cancel()
		}
		return control.Response{OK: true, UID: "vm", InitLogs: logs}, nil
	}
	var out, errOut bytes.Buffer
	cmd := newRootCmd()
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"init-logs", "vm", "-f", "--interval=5ms"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "t1 ERROR one\nt2 ERROR two\nt3 ERROR rebooted\n" {
		t.Fatalf("output = %q", got)
	}
	if len(afters) != 4 || afters[0] != 0 || afters[1] != 1 || afters[2] != 2 || afters[3] != 0 {
		t.Fatalf("cursors = %v", afters)
	}
	if !strings.Contains(errOut.String(), "restarted") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestInitLogsCommandErrorsAndDisabled(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	uid = ""
	response := control.Response{OK: true, InitLogs: &guestlog.Snapshot{}}
	controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
		}
		return response, nil
	}
	run := func(args ...string) (string, string, error) {
		var out, errOut bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append([]string{"init-logs"}, args...))
		err := cmd.Execute()
		return out.String(), errOut.String(), err
	}
	if _, stderr, err := run("vm"); err != nil || !strings.Contains(stderr, "not enabled") {
		t.Fatalf("disabled: %q %v", stderr, err)
	}
	response = control.Response{Error: "guest init logs are not supported by this daemon; upgrade kube-vm"}
	if _, _, err := run("vm"); err == nil || !strings.Contains(err.Error(), "upgrade kube-vm") {
		t.Fatalf("daemon error lost: %v", err)
	}
	if _, _, err := run(); err == nil || !strings.Contains(err.Error(), "uid is required") {
		t.Fatalf("missing uid: %v", err)
	}
	if _, _, err := run("vm", "--interval=0s"); err == nil {
		t.Fatal("zero interval accepted")
	}
}
