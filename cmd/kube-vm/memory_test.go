package main

import (
	"flag"
	"testing"

	"kube-vm/kubevm"
)

func TestStandaloneMemoryFlags(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		invalid bool
	}{
		{nil, false},
		{[]string{"--memory-balancing"}, false},
		{[]string{"--memory-balancing", "--memory-min=64"}, false},
		{[]string{"--memory-min=64"}, true},
		{[]string{"--memory-balancing", "--memory-min=0"}, true},
		{[]string{"--memory-balancing", "--memory-min=1025"}, true},
	} {
		opts := kubevm.DefaultOptions()
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		registerMemoryFlags(flags, &opts)
		if err := flags.Parse(tc.args); err != nil {
			t.Fatal(err)
		}
		if err := validateMemoryFlags(flags, opts); (err != nil) != tc.invalid {
			t.Fatalf("args=%v: %v", tc.args, err)
		}
		if len(tc.args) > 0 && tc.args[0] == "--memory-balancing" && !opts.MemoryBalancing {
			t.Fatal("opt-in not propagated")
		}
	}
}
