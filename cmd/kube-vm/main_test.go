package main

import (
	"flag"
	"reflect"
	"testing"

	"kube-vm/kubevm"
)

func TestStandaloneBlockIOFlags(t *testing.T) {
	for _, args := range [][]string{nil, {"run", "--io-uring-block", "--io-uring-queue-depth", "64"}} {
		opts := kubevm.DefaultOptions()
		flags := flag.NewFlagSet("kube-vm", flag.ContinueOnError)
		registerBlockIOFlags(flags, &opts)
		if err := flags.Parse(standaloneArgs(args)); err != nil {
			t.Fatal(err)
		}
		wantEnabled, wantDepth := len(args) > 0, 32
		if wantEnabled {
			wantDepth = 64
		}
		if opts.IOUring != wantEnabled || opts.IOUringQueueDepth != wantDepth {
			t.Fatalf("options = (%v, %d), want (%v, %d)", opts.IOUring, opts.IOUringQueueDepth, wantEnabled, wantDepth)
		}
	}
}
func TestStandaloneArgsIgnoresLeadingStartVerb(t *testing.T) {
	got := standaloneArgs([]string{"start", "--mem", "2048", "--cpu", "4"})
	want := []string{"--mem", "2048", "--cpu", "4"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("standaloneArgs() = %#v, want %#v", got, want)
	}
}

func TestStandaloneArgsLeavesFlagsAlone(t *testing.T) {
	got := standaloneArgs([]string{"--mem", "2048", "--cpu", "4"})
	want := []string{"--mem", "2048", "--cpu", "4"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("standaloneArgs() = %#v, want %#v", got, want)
	}
}
