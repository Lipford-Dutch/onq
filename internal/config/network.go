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
// the last four bytes, 6to4 (RFC 3056) in bytes 2 to 5.
var (
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4 = netip.MustParsePrefix("2002::/16")
)

// embeddedIPv4 is the IPv4 address a NAT64 or 6to4 address reaches.
func embeddedIPv4(ip netip.Addr) (netip.Addr, bool) {
	b := ip.As16()
	switch {
	case !ip.Is6():
		return netip.Addr{}, false
	case nat64.Contains(ip):
		return netip.AddrFrom4([4]byte(b[12:16])), true
	case sixTo4.Contains(ip):
		return netip.AddrFrom4([4]byte(b[2:6])), true
	}
	return netip.Addr{}, false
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
	// The IPv4 address inside a NAT64 or 6to4 address must pass as if it
	// were dialed itself.
	if v4, ok := embeddedIPv4(ip); ok && !n.permits(v4) {
		return false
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
