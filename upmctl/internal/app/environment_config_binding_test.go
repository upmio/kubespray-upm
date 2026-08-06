package app

import "testing"

func TestLegacyCIDRNormalizesConfigHostPrefixToCanonicalNetwork(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		mask   string
		want   string
	}{
		{name: "bridge subnet", prefix: "192.168.25", mask: "255.255.240.0", want: "192.168.16.0/20"},
		{name: "class c", prefix: "10.0.42", mask: "255.255.255.0", want: "10.0.42.0/24"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := legacyCIDR(tt.prefix, tt.mask); got != tt.want {
				t.Fatalf("legacyCIDR(%q, %q) = %q, want %q", tt.prefix, tt.mask, got, tt.want)
			}
		})
	}
}

func TestLegacyCIDRRejectsInvalidAddressOrMask(t *testing.T) {
	for _, tt := range []struct {
		prefix string
		mask   string
	}{
		{prefix: "not-an-ip", mask: "255.255.255.0"},
		{prefix: "192.168.25", mask: "not-a-mask"},
		{prefix: "192.168.25", mask: "255.0.255.0"},
	} {
		if got := legacyCIDR(tt.prefix, tt.mask); got != "" {
			t.Errorf("legacyCIDR(%q, %q) = %q, want empty", tt.prefix, tt.mask, got)
		}
	}
}
