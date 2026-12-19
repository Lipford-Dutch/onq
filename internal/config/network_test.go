package config

import (
	"net/netip"
	"testing"
)

func TestNetwork(t *testing.T) {
	for _, tc := range []struct {
		yaml        string
		allow, deny []string
	}{
		{"{}", []string{"127.0.0.1", "::1", "10.2.3.4", "fd00::1"}, []string{"169.254.169.254", "::ffff:169.254.169.254", "fd00:ec2::254%eth0", "100.100.100.200", "168.63.129.16"}},
		{"{allow_private: false}", []string{"8.8.8.8", "2606:4700:4700::1111"}, []string{"127.0.0.1", "::1", "::ffff:127.0.0.1", "10.0.0.1", "172.20.1.1", "192.168.1.1", "fd00::1", "fe80::1", "100.64.1.1", "0.0.0.0"}},
		{"{allow_private: false, allow_cidrs: [127.0.0.0/8, 169.254.0.0/16], deny_cidrs: [127.0.0.2/32]}", []string{"127.0.0.1"}, []string{"127.0.0.2", "169.254.169.254"}},
		{"{block_metadata: false, deny_cidrs: [10.0.0.0/8]}", []string{"169.254.169.254"}, []string{"10.0.0.1"}},
	} {
		cfg, err := loadText(t, "network: "+tc.yaml)
		if err != nil {
			t.Fatal(err)
		}
		for want, addrs := range map[bool][]string{true: tc.allow, false: tc.deny} {
			for _, addr := range addrs {
				if cfg.Network.permits(netip.MustParseAddr(addr)) != want {
					t.Errorf("%s: %s want permitted=%t", tc.yaml, addr, want)
				}
			}
		}
	}
	for _, key := range []string{"allow_cidrs", "deny_cidrs"} {
		for _, bad := range []string{"10.1.2.3/33", "invalid", "''"} {
			if _, err := loadText(t, "network:\n  "+key+": ["+bad+"]"); err == nil {
				t.Errorf("accepted bad %s: %q", key, bad)
			}
		}
	}
}
