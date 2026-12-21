package config

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// Network governs direct workflow HTTP connections. Both switches default to true.
type Network struct {
	AllowPrivate  *bool          `yaml:"allow_private"`
	BlockMetadata *bool          `yaml:"block_metadata"`
	AllowCIDRs    []netip.Prefix `yaml:"allow_cidrs"`
	DenyCIDRs     []netip.Prefix `yaml:"deny_cidrs"`
}

// Prefix.UnmarshalText accepts empty text as a zero value. A rule must
// always name a valid network.
func (n Network) validate() error {
	for key, prefixes := range map[string][]netip.Prefix{"allow_cidrs": n.AllowCIDRs, "deny_cidrs": n.DenyCIDRs} {
		for i, p := range prefixes {
			if !p.IsValid() {
				return fmt.Errorf("network.%s[%d]: expected a CIDR prefix", key, i)
			}
		}
	}
	return nil
}

var metadata = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"), netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("100.100.100.200"), netip.MustParseAddr("168.63.129.16"),
}
var shared = netip.MustParsePrefix("100.64.0.0/10")

// IPv6 prefixes that carry an IPv4 address: NAT64 (RFC 6052) holds it in
// the last four bytes, the local-use NAT64 prefix (RFC 8215) where RFC 6052
// puts it for the prefix length the operator chose, 6to4 (RFC 3056) in
// bytes 2 to 5, Teredo (RFC 4380) the server in bytes 4 to 7 and the client
// inverted in the last four, and an IPv4-compatible address (::a.b.c.d) in
// the last four.
var (
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	sixTo4     = netip.MustParsePrefix("2002::/16")
	teredo     = netip.MustParsePrefix("2001::/32")
	compatible = netip.MustParsePrefix("::/96")
)

// embeddedIPv4 lists the IPv4 addresses an IPv6 address may reach through
// a translator or tunnel.
func embeddedIPv4(ip netip.Addr) []netip.Addr {
	if !ip.Is6() || ip.Is4In6() {
		return nil
	}
	b := ip.As16()
	at := func(i ...int) netip.Addr { return netip.AddrFrom4([4]byte{b[i[0]], b[i[1]], b[i[2]], b[i[3]]}) }
	switch {
	case nat64.Contains(ip):
		return []netip.Addr{at(12, 13, 14, 15)}
	case nat64Local.Contains(ip):
		// RFC 6052 prefix lengths /48, /56, /64 and /96 (byte 8 is skipped).
		return []netip.Addr{at(6, 7, 9, 10), at(7, 9, 10, 11), at(9, 10, 11, 12), at(12, 13, 14, 15)}
	case sixTo4.Contains(ip):
		return []netip.Addr{at(2, 3, 4, 5)}
	case teredo.Contains(ip):
		client := netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
		return []netip.Addr{at(4, 5, 6, 7), client}
	case compatible.Contains(ip) && ip != netip.IPv6Unspecified() && ip != netip.IPv6Loopback():
		return []netip.Addr{at(12, 13, 14, 15)}
	}
	return nil
}

func containsIP(prefixes []netip.Prefix, ip netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(ip) || (ip.Is4() && p.Addr().Is4In6() && p.Contains(netip.AddrFrom16(ip.As16()))) {
			return true
		}
	}
	return false
}

func (n Network) permits(ip netip.Addr) bool {
	ip = ip.WithZone("").Unmap()
	// An IPv4 address inside a NAT64, 6to4, Teredo or IPv4-compatible
	// address must pass as if it were dialed itself.
	for _, v4 := range embeddedIPv4(ip) {
		if !n.permits(v4) {
			return false
		}
	}
	if n.BlockMetadata == nil || *n.BlockMetadata {
		// All of link-local: cloud metadata and credential services live
		// there (169.254.169.254, 169.254.170.2), as well as the fixed list.
		if ip.IsLinkLocalUnicast() {
			return false
		}
		for _, addr := range metadata {
			if addr == ip {
				return false
			}
		}
	}
	if containsIP(n.DenyCIDRs, ip) {
		return false
	}
	if containsIP(n.AllowCIDRs, ip) || n.AllowPrivate == nil || *n.AllowPrivate {
		return true
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !shared.Contains(ip)
}

// Control runs for each numeric candidate after resolution, before connect.
func (n Network) control(_, address string, _ syscall.RawConn) error {
	peer, err := netip.ParseAddrPort(address)
	if err != nil || !n.permits(peer.Addr()) {
		return fmt.Errorf("network policy blocked %s", address)
	}
	return nil
}

func (n Network) client() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// A proxy would resolve the target itself and hide its address from Control.
	tr.Proxy = nil
	tr.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: n.control}).DialContext
	return &http.Client{Transport: tr}
}

var defaultClient = (Network{}).client()

type networkKey struct{}

// WithNetwork shares a connection pool across runs and poll requests.
func (c Config) WithNetwork(ctx context.Context) context.Context {
	return context.WithValue(ctx, networkKey{}, c.Network.client())
}

func HTTPClient(ctx context.Context) *http.Client {
	if c, _ := ctx.Value(networkKey{}).(*http.Client); c != nil {
		return c
	}
	return defaultClient
}

// HTTPTransport follows the server through validation and tool discovery,
// which operate on the server map independently of the rest of Config.
func (s MCPServer) HTTPTransport() http.RoundTripper {
	if s.transport != nil {
		return s.transport
	}
	return defaultClient.Transport
}
