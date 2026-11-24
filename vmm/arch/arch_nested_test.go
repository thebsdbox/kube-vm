//go:build linux

package arch

import (
	"slices"
	"testing"

	"kube-vm/kvm"
)

func TestConfigureNestedCPUID(t *testing.T) {
	tests := []struct {
		name    string
		cpuid   []kvm.CPUIDEntry2
		enabled bool
		wantVMX bool
		wantSVM bool
		wantErr bool
	}{
		{
			name: "disabled",
			cpuid: []kvm.CPUIDEntry2{
				{Function: 1, ECX: 1<<5 | 1<<0},
				{Function: 0x80000001, ECX: 1<<2 | 1<<0},
			},
		},
		{
			name: "Intel support",
			cpuid: []kvm.CPUIDEntry2{
				{Function: 1, ECX: 1<<5 | 1<<0},
				{Function: 0x80000001, ECX: 1 << 0},
			},
			enabled: true,
			wantVMX: true,
		},
		{
			name: "AMD support",
			cpuid: []kvm.CPUIDEntry2{
				{Function: 1, ECX: 1 << 0},
				{Function: 0x80000001, ECX: 1<<2 | 1<<0},
			},
			enabled: true,
			wantSVM: true,
		},
		{
			name:    "unavailable",
			cpuid:   []kvm.CPUIDEntry2{{Function: 1}},
			enabled: true,
			wantErr: true,
		},
		{
			name: "conflicting vendors",
			cpuid: []kvm.CPUIDEntry2{
				{Function: 1, ECX: 1 << 5},
				{Function: 0x80000001, ECX: 1 << 2},
			},
			enabled: true,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := slices.Clone(tt.cpuid)
			got, err := configureNestedCPUID(tt.cpuid, tt.enabled)
			if (err != nil) != tt.wantErr {
				t.Fatalf("configureNestedCPUID() error = %v, wantErr %t", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if !slices.Equal(tt.cpuid, original) {
				t.Fatal("modified host-supported CPUID table")
			}
			for _, entry := range got {
				switch entry.Function {
				case 1:
					if enabled := entry.ECX&(1<<5) != 0; enabled != tt.wantVMX {
						t.Errorf("VMX exposed = %t, want %t", enabled, tt.wantVMX)
					}
					if entry.ECX&1 == 0 {
						t.Error("unrelated basic CPUID feature was cleared")
					}
				case 0x80000001:
					if enabled := entry.ECX&(1<<2) != 0; enabled != tt.wantSVM {
						t.Errorf("SVM exposed = %t, want %t", enabled, tt.wantSVM)
					}
					if entry.ECX&1 == 0 {
						t.Error("unrelated extended CPUID feature was cleared")
					}
				}
			}
		})
	}
}
