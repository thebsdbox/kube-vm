package main

import (
	"io"
	"strings"
	"testing"

	"kube-vm/control"

	"github.com/spf13/cobra"
)

func TestNoEncryptionCommandPayloads(t *testing.T) {
	oldDial, oldUID := controlDial, uid
	t.Cleanup(func() { controlDial, uid = oldDial, oldUID })
	for _, action := range []string{"pause", "save", "restore", "start"} {
		for _, flag := range []string{"", "--no-encryption=false", "--no-encryption"} {
			t.Run(action+"/"+flag, func(t *testing.T) {
				uid = ""
				var cmd *cobra.Command
				args := []string{"vm"}
				switch action {
				case "pause":
					cmd = newPauseCmd()
					args = append(args, "--to-disk")
				case "save":
					cmd = newSaveCmd()
					args = append(args, "--path", "checkpoint")
				case "restore":
					cmd = newRestoreCmd()
					args = append(args, "--path", "checkpoint")
				case "start":
					cmd = newStartCmd()
					args = append(args, "--snapshot", "checkpoint", "--detach")
				}
				if flag != "" {
					args = append(args, flag)
				}
				calls := 0
				controlDial = func(_ string, gotAction string, payload map[string]any) (control.Response, error) {
					if gotAction == "list" {
						return control.Response{OK: true, VMs: []control.VMSummary{{UID: "vm"}}}, nil
					}
					calls++
					value, present := payload["no_encryption"]
					want := flag == "--no-encryption"
					if gotAction != action || payload["uid"] != "vm" || present != want || (present && value != true) {
						t.Fatalf("action=%s payload=%+v want opt-out=%t", gotAction, payload, want)
					}
					if (action == "save" || action == "restore") && payload["path"] != "checkpoint" {
						t.Fatalf("lost path: %+v", payload)
					}
					return control.Response{OK: true, UID: "vm"}, nil
				}
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				cmd.SetArgs(args)
				if err := cmd.Execute(); err != nil || calls != 1 {
					t.Fatalf("err=%v calls=%d", err, calls)
				}
			})
		}
	}
}

func TestNoEncryptionRequiresPersistenceBeforeDial(t *testing.T) {
	oldDial := controlDial
	t.Cleanup(func() { controlDial = oldDial })
	controlDial = func(string, string, map[string]any) (control.Response, error) {
		t.Fatal("invalid opt-out must fail before any dial")
		return control.Response{}, nil
	}
	for _, tc := range []struct {
		cmd      *cobra.Command
		required string
	}{
		{newPauseCmd(), "--to-disk"},
		{newStartCmd(), "--snapshot"},
	} {
		tc.cmd.SetOut(io.Discard)
		tc.cmd.SetErr(io.Discard)
		tc.cmd.SetArgs([]string{"vm", "--no-encryption"})
		if err := tc.cmd.Execute(); err == nil || !strings.Contains(err.Error(), tc.required) {
			t.Fatalf("expected %s requirement, got %v", tc.required, err)
		}
	}
	if newTemplateSaveCmd().Flags().Lookup("no-encryption") != nil || newTemplateStartCmd().Flags().Lookup("no-encryption") != nil {
		t.Fatal("one-shot encryption option leaked into template flags")
	}
}
