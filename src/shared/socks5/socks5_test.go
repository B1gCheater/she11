package socks5

import (
	"bytes"
	"errors"
	"testing"
)

func TestParseUDPDomainRoundTrip(t *testing.T) {
	b := AppendUDPHeader(nil, UDPHeader{Atyp: AtypDomain, Addr: []byte("example.com"), Port: 443})
	b = append(b, 'h', 'i')
	h, err := ParseUDP(b)
	if err != nil {
		t.Fatal(err)
	}
	if h.Atyp != AtypDomain || h.Host != "example.com" || h.Port != 443 {
		t.Fatalf("unexpected header: %+v", h)
	}
	if string(b[h.DataOffset:]) != "hi" {
		t.Fatalf("bad payload offset: %q", b[h.DataOffset:])
	}
	if got := h.Target(); got != "example.com:443" {
		t.Fatalf("target = %q", got)
	}
}

func TestParseUDPIPv4AndIPv6(t *testing.T) {
	b := AppendUDPHeader(nil, UDPHeader{Atyp: AtypIPv4, Addr: []byte{127, 0, 0, 1}, Port: 53})
	h, err := ParseUDP(b)
	if err != nil || h.Host != "127.0.0.1" || h.Target() != "127.0.0.1:53" {
		t.Fatalf("ipv4: %+v %v", h, err)
	}
	ip6 := make([]byte, 16)
	ip6[15] = 1
	b = AppendUDPHeader(nil, UDPHeader{Atyp: AtypIPv6, Addr: ip6, Port: 53})
	h, err = ParseUDP(b)
	if err != nil || h.Host != "::1" {
		t.Fatalf("ipv6: %+v %v", h, err)
	}
}

func TestParseUDPFragmented(t *testing.T) {
	b := []byte{0, 0, 1, AtypIPv4, 1, 2, 3, 4, 0, 80}
	if _, err := ParseUDP(b); !errors.Is(err, ErrFragmented) {
		t.Fatalf("want ErrFragmented, got %v", err)
	}
}

func TestParseUDPShort(t *testing.T) {
	for _, b := range [][]byte{{}, {0, 0, 0}, {0, 0, 0, AtypIPv4}, {0, 0, 0, AtypDomain, 4, 'a'}} {
		if _, err := ParseUDP(b); err == nil {
			t.Fatalf("short datagram accepted: %v", b)
		}
	}
}

func TestHeaderBytesEchoesRequest(t *testing.T) {
	b := AppendUDPHeader(nil, UDPHeader{Atyp: AtypDomain, Addr: []byte("a.b"), Port: 9})
	h, err := ParseUDP(append(b, 1, 2, 3))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(h.HeaderBytes(), b[3:]) {
		t.Fatalf("header bytes differ: %x vs %x", h.HeaderBytes(), b[3:])
	}
}
