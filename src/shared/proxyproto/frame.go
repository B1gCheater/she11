// Package proxyproto carries SOCKS5 UDP datagrams over a reliable she11
// stream. Each datagram is preceded by a 4-byte big-endian length so the
// receiver can split the stream back into datagrams. The relay stays a dumb
// byte copier; no datagram transport is required.
package proxyproto

import (
	"encoding/binary"
	"fmt"
	"io"
)

// MaxFrame is large enough for a 65507-byte UDP payload plus the SOCKS5
// header and leaves room for future extensions.
const MaxFrame = 128 << 10

// WriteFrame writes one length-prefixed datagram. Callers that share a stream
// must serialize calls with their own mutex.
func WriteFrame(w io.Writer, p []byte) error {
	if len(p) == 0 || len(p) > MaxFrame {
		return fmt.Errorf("proxyproto: invalid frame size %d", len(p))
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(p)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(p)
	return err
}

// ReadFrame reads one length-prefixed datagram.
func ReadFrame(r io.Reader) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n == 0 || n > MaxFrame {
		return nil, fmt.Errorf("proxyproto: invalid frame size %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}
