package commander

import (
	"net"
	"strings"
	"testing"
)

func TestConfigIPProtocolDefaultsAndValidation(t *testing.T) {
	var cfg Config
	cfg.Defaults()
	if cfg.General.IPProtocol != "auto" {
		t.Fatalf("default ip_protocol = %q, want auto", cfg.General.IPProtocol)
	}
	for _, v := range []string{"auto", "ipv4", "ipv6", "prefer-ipv4", "prefer-ipv6"} {
		cfg.General.IPProtocol = v
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(%q): %v", v, err)
		}
	}
	cfg.General.IPProtocol = "ipv5"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid ip_protocol to be rejected")
	}
}

func TestDialAuthAddressFamilyPolicy(t *testing.T) {
	clientTLS, serverTLS := relayTestTLS(t)
	srv := startTestRelay(t, serverTLS, "v4-only", &testRelay{})
	c := testCommander(clientTLS)

	c.cfg.General.IPProtocol = "ipv4"
	lc, err := c.dialAuth(srv.Addr, srv.Password, "tcp")
	if err != nil {
		t.Fatalf("ipv4 dial: %v", err)
	}
	_ = lc.conn.CloseWithError(0, "done")

	// A v4 literal plus strict ipv6 must fail before dialing instead of
	// silently using the other family.
	c.cfg.General.IPProtocol = "ipv6"
	if _, err := c.dialAuth(srv.Addr, srv.Password, "tcp"); err == nil || !strings.Contains(err.Error(), "is IPv4") {
		t.Fatalf("ipv6 against v4 literal: err = %v, want IPv4 mismatch", err)
	}

	// A literal leaves no family choice, so prefer-* accepts it.
	c.cfg.General.IPProtocol = "prefer-ipv6"
	lc, err = c.dialAuth(srv.Addr, srv.Password, "tcp")
	if err != nil {
		t.Fatalf("prefer-ipv6 against v4 literal: %v", err)
	}
	_ = lc.conn.CloseWithError(0, "done")
}

func TestDialAuthIPv6Loopback(t *testing.T) {
	probe, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	_ = probe.Close()

	clientTLS, serverTLS := relayTestTLS(t)
	srv := startTestRelayAt(t, serverTLS, "v6-loopback", &testRelay{}, "[::1]:0")
	c := testCommander(clientTLS)
	c.cfg.General.IPProtocol = "ipv6"

	lc, err := c.dialAuth(srv.Addr, srv.Password, "tcp")
	if err != nil {
		t.Fatalf("ipv6 dial: %v", err)
	}
	_ = lc.conn.CloseWithError(0, "done")
}
