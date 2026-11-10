package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestDeleteMultipleUIDsSequentially(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	for _, command := range []string{"delete", "remove", "rm"} {
		t.Run(command, func(t *testing.T) {
			var calls []string
			deleting := false
			controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
				if action == "list" {
					if deleting {
						t.Fatal("prefix resolved after destructive requests began")
					}
					return control.Response{OK: true, VMs: []control.VMSummary{{UID: "alpha"}, {UID: "beta"}, {UID: "gamma"}}}, nil
				}
				if action != "delete" {
					t.Fatalf("unexpected action: %s", action)
				}
				deleting = true
				calls = append(calls, payload["uid"].(string))
				return control.Response{OK: true}, nil
			}
			var output bytes.Buffer
			cmd := newRootCmd()
			cmd.SetOut(&output)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{command, "--uid", "al", "be", "ga", "alpha"})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(calls, ","); got != "alpha,beta,gamma" {
				t.Fatalf("sequential requests=%q", got)
			}
			if got := output.String(); got != "deleted uid=alpha\ndeleted uid=beta\ndeleted uid=gamma\n" {
				t.Fatalf("output=%q", got)
			}
		})
	}
}

func TestDeleteBatchContinuesAfterErrors(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	var calls []string
	controlDial = func(_ string, action string, payload map[string]any) (control.Response, error) {
		if action == "list" {
			return control.Response{OK: true, VMs: []control.VMSummary{
				{UID: "one"}, {UID: "two"}, {UID: "three"}, {UID: "four"},
			}}, nil
		}
		if action != "delete" {
			t.Fatalf("unexpected action: %s", action)
		}
		target := payload["uid"].(string)
		calls = append(calls, target)
		switch target {
		case "two":
			return control.Response{Error: "VM is running"}, nil
		case "three":
			return control.Response{}, errors.New("socket error")
		}
		return control.Response{OK: true}, nil
	}
	var output bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&output)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"delete", "one", "missing", "two", "three", "four"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("batch failures not reported")
	}
	for _, want := range []string{"missing", "two", "VM is running", "three", "socket error"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q: %v", want, err)
		}
	}
	if strings.Join(calls, ",") != "one,two,three,four" || output.String() != "deleted uid=one\ndeleted uid=four\n" {
		t.Fatalf("batch skipped targets or reported failed targets as deleted: %v, %q", calls, output.String())
	}
}

func TestDeleteRequiresUnambiguousTargets(t *testing.T) {
	oldDial, oldUID, oldSocket := controlDial, uid, socketPath
	t.Cleanup(func() { controlDial, uid, socketPath = oldDial, oldUID, oldSocket })
	for _, args := range [][]string{{"delete"}, {"delete", "a"}} {
		controlDial = func(_ string, action string, _ map[string]any) (control.Response, error) {
			if action != "list" || len(args) == 1 {
				t.Fatalf("unsafe request: %s", action)
			}
			return control.Response{OK: true, VMs: []control.VMSummary{{UID: "alpha"}, {UID: "another"}}}, nil
		}
		cmd := newRootCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatal("missing or ambiguous UID accepted")
		}
	}
}
