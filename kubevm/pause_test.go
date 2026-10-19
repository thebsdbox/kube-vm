package kubevm

import (
	"testing"

	"kube-vm/control"
	"kube-vm/vmm"
)

func TestVMServerPauseOptions(t *testing.T) {
	s := &vmServer{vms: map[string]*vmController{
		"vm":    {vm: &vmm.VM{}},
		"stale": nil,
		"empty": {},
	}}
	for _, opts := range []control.PauseOptions{{}, {ToDisk: true}, {WakeOnNetwork: true}, {ToDisk: true, WakeOnNetwork: true}} {
		if err := s.PauseWithOptions("vm", opts); err != nil {
			t.Fatal(err)
		}
		if err := s.Resume("vm"); err != nil {
			t.Fatal(err)
		}
		for _, uid := range []string{"missing", "stale", "empty"} {
			if err := s.PauseWithOptions(uid, opts); err == nil {
				t.Fatalf("pause accepted unavailable VM %q", uid)
			}
		}
	}
	if err := s.Pause("vm"); err != nil {
		t.Fatal(err)
	}
	if err := s.Resume("vm"); err != nil {
		t.Fatal(err)
	}
}
