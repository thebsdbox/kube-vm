package egress

import (
	"net"
	"testing"
)

func TestSafeIP(t *testing.T) {
	tests := []struct {
		ip                  string
		public, withPrivate bool
	}{
		{"8.8.8.8", true, true},
		{"93.184.216.34", true, true},
		{"2606:4700::1111", true, true},
		{"10.249.1.2", false, false},
		{"127.0.0.1", false, false},
		{"::ffff:127.0.0.1", false, false},
		{"::ffff:10.249.0.1", false, false},
		{"0.0.0.0", false, false},
		{"0.1.2.3", false, false},
		{"169.254.169.254", false, false},
		{"224.0.0.1", false, false},
		{"255.255.255.255", false, false},
		{"::1", false, false},
		{"::", false, false},
		{"fe80::1", false, false},
		{"ff02::1", false, false},
		{"64:ff9b::7f00:1", false, false},
		{"192.168.1.1", false, true},
		{"10.0.0.5", false, true},
		{"172.16.0.1", false, true},
		{"100.64.0.1", false, true},
		{"198.18.0.1", false, true},
		{"fd00::1", false, true},
		{"::ffff:192.168.1.1", false, true},
	}
	for _, tt := range tests {
		ip := net.ParseIP(tt.ip)
		if got := safeIP(ip, false); got != tt.public {
			t.Errorf("safeIP(%s, false) = %v, want %v", tt.ip, got, tt.public)
		}
		if got := safeIP(ip, true); got != tt.withPrivate {
			t.Errorf("safeIP(%s, true) = %v, want %v", tt.ip, got, tt.withPrivate)
		}
	}
	if safeIP(nil, true) {
		t.Error("safeIP(nil) = true")
	}
}
