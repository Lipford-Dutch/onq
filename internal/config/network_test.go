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
		// block_metadata covers all of link-local, and an IPv4 address inside
		// NAT64 or 6to4 is checked as if it were dialed.
		{"{}", []string{"64:ff9b::a00:1", "2002:a00:1::1", "64:ff9b::808:808"}, []string{"169.254.170.2", "169.254.1.1", "fe80::1", "fe80::1%eth0", "64:ff9b::a9fe:a9fe", "64:ff9b::a9fe:aa02", "2002:a9fe:a9fe::1", "64:ff9b::6464:64c8"}},
		{"{allow_private: false}", []string{"64:ff9b::808:808", "2002:808:808::1"}, []string{"64:ff9b::a00:1", "64:ff9b::7f00:1", "2002:c0a8:101::1", "2002:a00:1::"}},
		// The local-use NAT64 prefix, IPv4-compatible and Teredo addresses too.
		{"{}", []string{"64:ff9b:1::808:808", "::808:808", "2001:0:808:808::f7f7:f7f7", "::1", "::"}, []string{"64:ff9b:1::a9fe:a9fe", "::a9fe:a9fe", "2001::5601:5601", "2001:0:a9fe:a9fe::f7f7:f7f7"}},
		// Strict mode reaches public IPv4 through the local-use NAT64 prefix.
		{"{allow_private: false}", []string{"::808:808", "2001:0:808:808::f7f7:f7f7", "64:ff9b:1::808:808"}, []string{"::a00:1", "64:ff9b:1::a00:1", "2001:0:808:808::f5ff:fffe"}},
		{"{block_metadata: false}", []string{"169.254.170.2", "fe80::1", "64:ff9b::a9fe:a9fe"}, nil},
		{"{block_metadata: false, deny_cidrs: [10.0.0.0/8]}", nil, []string{"64:ff9b::a00:1", "2002:a00:1::1"}},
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
