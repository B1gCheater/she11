package transport

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

func fakeLookup(addrs ...string) LookupNetIPFunc {
	return func(context.Context, string, string) ([]netip.Addr, error) {
		out := make([]netip.Addr, 0, len(addrs))
		for _, s := range addrs {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, nil
	}
}

func TestParseIPProtocol(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want IPProtocol
	}{
		{"", IPProtocolAuto},
		{"AUTO", IPProtocolAuto},
		{" ipv4 ", IPProtocolIPv4},
		{"ipv6", IPProtocolIPv6},
		{"prefer-ipv4", IPProtocolPreferV4},
		{"Prefer-IPv6", IPProtocolPreferV6},
	} {
		got, err := ParseIPProtocol(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseIPProtocol(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	if _, err := ParseIPProtocol("ipv5"); err == nil {
		t.Fatal("expected invalid ip_protocol to be rejected")
	}
}

func TestDialGroupsWithLookup(t *testing.T) {
	groups, err := DialGroupsWithLookup(context.Background(), "relay.example.com:2079",
		IPProtocolIPv4, fakeLookup("192.0.2.10"))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{net.JoinHostPort("192.0.2.10", "2079")}}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("groups = %v, want %v", groups, want)
	}
}

func TestDialGroupsWithLookupAutoResolves(t *testing.T) {
	groups, err := DialGroupsWithLookup(context.Background(), "relay.example.com:2079",
		IPProtocolAuto, fakeLookup("192.0.2.10", "2001:db8::10"))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{
		net.JoinHostPort("192.0.2.10", "2079"),
		net.JoinHostPort("2001:db8::10", "2079"),
	}}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("groups = %v, want %v", groups, want)
	}

	// A literal must still bypass the resolver in auto mode.
	literal, err := DialGroupsWithLookup(context.Background(), "192.0.2.10:2079",
		IPProtocolAuto, func(context.Context, string, string) ([]netip.Addr, error) {
			return nil, errors.New("resolver must not be called for a literal")
		})
	if err != nil || !reflect.DeepEqual(literal, [][]string{{"192.0.2.10:2079"}}) {
		t.Fatalf("literal groups = %v, err = %v", literal, err)
	}
}

func TestDialGroupsAutoUnchanged(t *testing.T) {
	groups, err := dialGroups(context.Background(), "relay.example.com:2079", IPProtocolAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"relay.example.com:2079"}}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("auto groups = %v, want %v", groups, want)
	}
}

func TestDialGroupsPolicy(t *testing.T) {
	const (
		host = "relay.example.com:2079"
		v4a  = "192.0.2.10"
		v4b  = "192.0.2.11"
		v6   = "2001:db8::10"
	)
	v4aHP := net.JoinHostPort(v4a, "2079")
	v4bHP := net.JoinHostPort(v4b, "2079")
	v6HP := net.JoinHostPort(v6, "2079")

	tests := []struct {
		name     string
		protocol IPProtocol
		addrs    []string
		want     [][]string
		wantErr  string
	}{
		{"ipv4 only v4", IPProtocolIPv4, []string{v4a, v6}, [][]string{{v4aHP}}, ""},
		{"ipv4 skips v6", IPProtocolIPv4, []string{v6, v4a, v4b}, [][]string{{v4aHP, v4bHP}}, ""},
		{"ipv6 only v6", IPProtocolIPv6, []string{v4a, v6}, [][]string{{v6HP}}, ""},
		{"prefer v4", IPProtocolPreferV4, []string{v6, v4a}, [][]string{{v4aHP}, {v6HP}}, ""},
		{"prefer v6", IPProtocolPreferV6, []string{v4a, v6}, [][]string{{v6HP}, {v4aHP}}, ""},
		{"prefer v4 falls back to v6", IPProtocolPreferV4, []string{v6}, [][]string{{v6HP}}, ""},
		{"prefer v6 falls back to v4", IPProtocolPreferV6, []string{v4a}, [][]string{{v4aHP}}, ""},
		{"ipv4 without A", IPProtocolIPv4, []string{v6}, nil, "no IPv4 address"},
		{"ipv6 without AAAA", IPProtocolIPv6, []string{v4a}, nil, "no IPv6 address"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			groups, err := dialGroups(context.Background(), host, tc.protocol, fakeLookup(tc.addrs...))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(groups, tc.want) {
				t.Fatalf("groups = %v, want %v", groups, tc.want)
			}
		})
	}
}

func TestDialGroupsLiteral(t *testing.T) {
	v4 := "192.0.2.10:2079"
	v6 := "[2001:db8::10]:2079"

	for _, tc := range []struct {
		name     string
		addr     string
		protocol IPProtocol
		want     string
		wantErr  string
	}{
		{"v4 literal with ipv4", v4, IPProtocolIPv4, v4, ""},
		{"v6 literal with ipv6", v6, IPProtocolIPv6, v6, ""},
		{"v4 literal with ipv6", v4, IPProtocolIPv6, "", "is IPv4"},
		{"v6 literal with ipv4", v6, IPProtocolIPv4, "", "is IPv6"},
		{"v4 literal with prefer-v6", v4, IPProtocolPreferV6, v4, ""},
		{"v6 literal with prefer-v4", v6, IPProtocolPreferV4, v6, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A literal must never consult the resolver.
			groups, err := dialGroups(context.Background(), tc.addr, tc.protocol, func(context.Context, string, string) ([]netip.Addr, error) {
				return nil, errors.New("resolver must not be called for a literal")
			})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(groups) != 1 || len(groups[0]) != 1 || groups[0][0] != tc.want {
				t.Fatalf("groups = %v, want [[%s]]", groups, tc.want)
			}
		})
	}
}

func TestDialGroupsResolveError(t *testing.T) {
	boom := errors.New("dns down")
	_, err := dialGroups(context.Background(), "relay.example.com:2079", IPProtocolIPv4, func(context.Context, string, string) ([]netip.Addr, error) {
		return nil, boom
	})
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped %v", err, boom)
	}
}
