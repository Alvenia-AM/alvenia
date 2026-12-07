// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"fmt"
	"net/netip"
	"syscall"
)

// unroutedNetworks complete the netip predicates: "this network" and carrier-grade NAT.
var unroutedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
}

// OutboundControl is the net.Dialer Control of the proxy's client. It checks the address actually dialled,
// after DNS resolution, so a remote cannot make Alvenia reach its own network through a redirect, an OCI
// token realm or a DNS answer, unless the address is in one of the allowed networks.
func OutboundControl(
	allowed []netip.Prefix,
) func(network string, address string, c syscall.RawConn) error {
	return func(_ string, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("outbound address %q: %w", address, err)
		}
		ip := ap.Addr().Unmap()
		for _, p := range allowed {
			if p.Contains(ip) {
				return nil
			}
		}
		if isInternal(ip) {
			return fmt.Errorf("%s is an internal address; allow its network with ALVENIA_PROXY_ALLOW_NETWORKS", ip)
		}
		return nil
	}
}

func isInternal(
	ip netip.Addr,
) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	for _, p := range unroutedNetworks {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
