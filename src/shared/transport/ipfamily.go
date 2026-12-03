package transport

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// IPProtocol is the commander's address-family policy for relay dialing.
// It only affects the commander -> relay leg; clients keep their own policy.
type IPProtocol string

const (
	IPProtocolAuto     IPProtocol = "auto"
	IPProtocolIPv4     IPProtocol = "ipv4"
	IPProtocolIPv6     IPProtocol = "ipv6"
	IPProtocolPreferV4 IPProtocol = "prefer-ipv4"
	IPProtocolPreferV6 IPProtocol = "prefer-ipv6"
)

// ParseIPProtocol validates and normalizes a configured ip_protocol value.
// The empty string means auto so an older config without the key keeps working.
func ParseIPProtocol(s string) (IPProtocol, error) {
	switch IPProtocol(strings.ToLower(strings.TrimSpace(s))) {
	case "", IPProtocolAuto:
		return IPProtocolAuto, nil
	case IPProtocolIPv4:
		return IPProtocolIPv4, nil
	case IPProtocolIPv6:
		return IPProtocolIPv6, nil
	case IPProtocolPreferV4:
		return IPProtocolPreferV4, nil
	case IPProtocolPreferV6:
		return IPProtocolPreferV6, nil
	default:
		return "", fmt.Errorf("invalid ip_protocol %q (want auto|ipv4|ipv6|prefer-ipv4|prefer-ipv6)", s)
	}
}

// DialGroups expands host:port into ordered candidate groups for the given
// address-family policy. Groups are tried in order; addresses inside one group
// belong to the same family and are interchangeable, so a caller may race them.
//
// auto returns the original addr untouched: the OS/library keeps its native
// behavior (TCP Happy Eyeballs, quic-go's own address selection).
func DialGroups(ctx context.Context, addr string, protocol IPProtocol) ([][]string, error) {
	return dialGroups(ctx, addr, protocol, net.DefaultResolver.LookupNetIP)
}

// LookupNetIPFunc resolves a host to addresses. Its signature matches
// net.Resolver.LookupNetIP so callers with an explicit resolver can inject it.
type LookupNetIPFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

// DialGroupsWithLookup is DialGroups with an injected resolver. Unlike
// DialGroups, "auto" also resolves hostnames through lookup (every address
// goes into one group so dialGroup can race them). Without that, an injected
// --dns/--doh setting would be bypassed by the dialer's system resolver.
func DialGroupsWithLookup(ctx context.Context, addr string, protocol IPProtocol, lookup LookupNetIPFunc) ([][]string, error) {
	if protocol != "" && protocol != IPProtocolAuto {
		return dialGroups(ctx, addr, protocol, lookup)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return [][]string{{net.JoinHostPort(ip.String(), port)}}, nil
	}
	if lookup == nil {
		return [][]string{{addr}}, nil
	}
	addrs, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	group := make([]string, 0, len(addrs))
	for _, ip := range addrs {
		group = append(group, net.JoinHostPort(ip.Unmap().String(), port))
	}
	return [][]string{group}, nil
}

func dialGroups(ctx context.Context, addr string, protocol IPProtocol, lookup LookupNetIPFunc) ([][]string, error) {
	switch protocol {
	case "", IPProtocolAuto:
		return [][]string{{addr}}, nil
	case IPProtocolIPv4, IPProtocolIPv6, IPProtocolPreferV4, IPProtocolPreferV6:
	default:
		return nil, fmt.Errorf("invalid ip_protocol %q", protocol)
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}

	// A literal address has only one family; there is nothing to resolve or
	// race. Strict policies reject a mismatch instead of silently dialing the
	// other family, so an operator never believes IPv6 was tested when it was
	// not. A prefer-* policy still accepts whatever single family is pinned.
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		ip = ip.Unmap()
		if protocol == IPProtocolIPv4 && !ip.Is4() {
			return nil, fmt.Errorf("%s is IPv6 but ip_protocol=ipv4", addr)
		}
		if protocol == IPProtocolIPv6 && ip.Is4() {
			return nil, fmt.Errorf("%s is IPv4 but ip_protocol=ipv6", addr)
		}
		return [][]string{{net.JoinHostPort(ip.String(), port)}}, nil
	}

	addrs, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	v4, v6 := splitNetIP(addrs)

	var order []IPProtocol
	switch protocol {
	case IPProtocolIPv4:
		order = []IPProtocol{IPProtocolIPv4}
	case IPProtocolIPv6:
		order = []IPProtocol{IPProtocolIPv6}
	case IPProtocolPreferV4:
		order = []IPProtocol{IPProtocolIPv4, IPProtocolIPv6}
	case IPProtocolPreferV6:
		order = []IPProtocol{IPProtocolIPv6, IPProtocolIPv4}
	}

	var groups [][]string
	for _, family := range order {
		ips := v4
		if family == IPProtocolIPv6 {
			ips = v6
		}
		if len(ips) == 0 {
			continue
		}
		group := make([]string, 0, len(ips))
		for _, ip := range ips {
			group = append(group, net.JoinHostPort(ip.String(), port))
		}
		groups = append(groups, group)
	}
	if len(groups) == 0 {
		want := "IPv4 or IPv6"
		if protocol == IPProtocolIPv4 {
			want = "IPv4"
		} else if protocol == IPProtocolIPv6 {
			want = "IPv6"
		}
		return nil, fmt.Errorf("no %s address for %s (ip_protocol=%s)", want, host, protocol)
	}
	return groups, nil
}

func splitNetIP(addrs []netip.Addr) (v4, v6 []netip.Addr) {
	for _, addr := range addrs {
		addr = addr.Unmap()
		if !addr.IsValid() {
			continue
		}
		if addr.Is4() {
			v4 = append(v4, addr)
		} else if addr.Is6() {
			v6 = append(v6, addr)
		}
	}
	return v4, v6
}
