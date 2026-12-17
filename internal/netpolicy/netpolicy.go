// Package netpolicy provides CIDR-based source-address allowlists for sftp2s3.
// Networks are expressed as a list of CIDRs (e.g. "203.0.113.0/24", "auto"); an
// empty list means "no restriction".
package netpolicy

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// Networks is a parsed set of allowed prefixes. A zero value allows all.
type Networks []netip.Prefix

// Parse converts CIDR strings into Networks. The special token "auto" (and "*"
// or "any") means allow-all and short-circuits the list. Each entry may be a
// CIDR prefix or a bare IP (treated as a /32 or /128 host route).
func Parse(raw []string) (Networks, error) {
	var n Networks
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		switch strings.ToLower(s) {
		case "any", "*", "0.0.0.0/0", "::/0":
			return Networks{}, nil // wildcard disables restriction
		}
		if prefix, err := netip.ParsePrefix(s); err == nil {
			n = append(n, prefix.Masked())
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			bits := 32
			if !addr.Is4() {
				bits = 128
			}
			n = append(n, netip.PrefixFrom(addr.Unmap(), bits))
			continue
		}
		return nil, fmt.Errorf("invalid network %q", s)
	}
	return n, nil
}

// Empty reports whether the list imposes no restriction.
func (n Networks) Empty() bool { return len(n) == 0 }

// Allowed reports whether addr falls inside the set. An empty set allows
// everything. IPv4-in-IPv6 addresses are unmapped before comparison so a v4
// allowlist matches a v4 connection presented as a mapped v6 address.
func (n Networks) Allowed(addr netip.Addr) bool {
	if n.Empty() {
		return true
	}
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range n {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// AddrFromNetAddr extracts a netip.Addr from a net.Addr (TCP/UDP), returning
// ok=false if it cannot be parsed.
func AddrFromNetAddr(a net.Addr) (netip.Addr, bool) {
	switch x := a.(type) {
	case *net.TCPAddr:
		if ip, ok := netip.AddrFromSlice(x.IP); ok {
			return ip.Unmap(), true
		}
	case *net.UDPAddr:
		if ip, ok := netip.AddrFromSlice(x.IP); ok {
			return ip.Unmap(), true
		}
	}
	if h, _, err := net.SplitHostPort(a.String()); err == nil {
		return AddrFromHost(h)
	}
	return AddrFromHost(a.String())
}

// AddrFromHost parses a bare IP host string (no port) to a netip.Addr.
func AddrFromHost(host string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}
