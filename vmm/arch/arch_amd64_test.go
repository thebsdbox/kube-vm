//go:build linux && amd64

package arch_test

import (
	"os"
	"testing"

	"kube-vm/vmm/arch"
)

func TestMMIOHole(t *testing.T) {
	sys, err := os.Open("/dev/kvm")
	if err != nil {
		requireKVM(t, err)
	}

	defer sys.Close()

	a, err := arch.New(sys, false)
	if err != nil {
		t.Fatal(err)
	}

	// too big for a single region
	mem := make([]byte, arch.MMIOHoleAddr+os.Getpagesize())

	rr, err := a.SetupMemory(mem)
	if err != nil {
		t.Fatal(err)
	}

	if len(rr) != 2 {
		t.Fatalf("len(rr) %d != 2", len(rr))
	}
}
