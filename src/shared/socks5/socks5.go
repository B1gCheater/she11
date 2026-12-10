// Package socks5 holds the small SOCKS5 surface the proxy needs: command
// codes, reply codes and the UDP request header. Only CONNECT and UDP
// ASSOCIATE are implemented; BIND and authentication are deliberately absent.
package socks5

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
)

const (
	Version = 0x05

	CmdConnect      = 0x01
	CmdBind         = 0x02
	CmdUDPAssociate = 0x03

	AtypIPv4   = 0x01
	AtypDomain = 0x03
	AtypIPv6   = 0x04

	RepSuccess             = 0x00
	RepGeneralFailure      = 0x01
	RepNetworkUnreachable  = 0x03
	RepHostUnreachable     = 0x04
	RepConnectionRefused   = 0x05
	RepCommandNotSupported = 0x07
	RepAddressNotSupported = 0x08
)

// ErrFragmented is returned for UDP datagrams with a non-zero FRAG byte.
// Reassembly is intentionally unsupported.
var ErrFragmented = errors.New("socks5: fragmented UDP datagrams are not supported")

// ErrShort means the datagram ended before the header did.
var ErrShort = errors.New("socks5: short UDP datagram")

// UDPHeader is one parsed SOCKS5 UDP request/response header.
type UDPHeader struct {
	Atyp       byte
	Addr       []byte // 4/16 bytes for IP, raw domain bytes for AtypDomain
	Host       string // textual host for resolution and logging
	Port       int
	DataOffset int
}

// Target returns the host:port the datagram is addressed to.
func (h UDPHeader) Target() string {
	return net.JoinHostPort(h.Host, strconv.Itoa(h.Port))
}

// HeaderBytes returns ATYP/ADDR/PORT (with the domain length byte when
// needed), which is the part a response must echo.
func (h UDPHeader) HeaderBytes() []byte {
	b := make([]byte, 0, 3+len(h.Addr))
	b = append(b, h.Atyp)
	if h.Atyp == AtypDomain {
		b = append(b, byte(len(h.Addr)))
	}
	b = append(b, h.Addr...)
	b = append(b, byte(h.Port>>8), byte(h.Port))
	return b
}

// ParseUDP validates and decodes a SOCKS5 UDP datagram. FRAG must be zero.
func ParseUDP(b []byte) (UDPHeader, error) {
	var h UDPHeader
	if len(b) < 4 {
		return h, ErrShort
	}
	if b[0] != 0 || b[1] != 0 {
		return h, errors.New("socks5: reserved bytes are not zero")
	}
	if b[2] != 0 {
		return h, ErrFragmented
	}
	h.Atyp = b[3]
	off := 4
	switch h.Atyp {
	case AtypIPv4:
		if len(b) < off+net.IPv4len+2 {
			return h, ErrShort
		}
		h.Addr = append([]byte(nil), b[off:off+net.IPv4len]...)
		h.Host = net.IP(h.Addr).String()
		off += net.IPv4len
	case AtypIPv6:
		if len(b) < off+net.IPv6len+2 {
			return h, ErrShort
		}
		h.Addr = append([]byte(nil), b[off:off+net.IPv6len]...)
		h.Host = net.IP(h.Addr).String()
		off += net.IPv6len
	case AtypDomain:
		if len(b) < off+1 {
			return h, ErrShort
		}
		n := int(b[off])
		off++
		if n == 0 || len(b) < off+n+2 {
			return h, ErrShort
		}
		h.Addr = append([]byte(nil), b[off:off+n]...)
		h.Host = string(h.Addr)
		off += n
	default:
		return h, fmt.Errorf("socks5: unsupported address type %d", h.Atyp)
	}
	h.Port = int(binary.BigEndian.Uint16(b[off : off+2]))
	off += 2
	h.DataOffset = off
	return h, nil
}

// AppendUDPHeader appends RSV(2) FRAG(1) ATYP(1) ADDR PORT to dst.
func AppendUDPHeader(dst []byte, h UDPHeader) []byte {
	dst = append(dst, 0, 0, 0)
	return append(dst, h.HeaderBytes()...)
}
