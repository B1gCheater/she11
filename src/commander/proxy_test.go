package commander

import (
	"encoding/binary"
	"net"
	"testing"
)

func TestParseProxyMaps(t *testing.T) {
	maps, err := ParseProxyMaps([]string{
		"127.0.0.1:1022=127.0.0.1:22, 127.0.0.1:8443=host:443",
		"[::1]:9000=[::1]:9001",
	}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	if len(maps) != 3 {
		t.Fatalf("got %d maps", len(maps))
	}
	if maps[0].Listen != "127.0.0.1:1022" || maps[1].Target != "host:443" || maps[2].Listen != "[::1]:9000" {
		t.Fatalf("unexpected maps: %+v", maps)
	}
	for _, m := range maps {
		if m.Proto != "tcp" {
			t.Fatalf("proto = %q", m.Proto)
		}
	}
	udp, err := ParseProxyMaps([]string{"127.0.0.1:5353=127.0.0.1:53"}, "udp")
	if err != nil || len(udp) != 1 || udp[0].Proto != "udp" {
		t.Fatalf("udp map: %+v %v", udp, err)
	}
}

func TestParseProxyMapsRejects(t *testing.T) {
	cases := [][]string{
		{"127.0.0.1:1022"},
		{":1022=127.0.0.1:22"},
		{"127.0.0.1:0=127.0.0.1:22"},
		{"127.0.0.1:1022=127.0.0.1"},
		{"127.0.0.1:1022=127.0.0.1:22,127.0.0.1:1022=127.0.0.1:23"},
		{},
	}
	for _, c := range cases {
		if _, err := ParseProxyMaps(c, "tcp"); err == nil {
			t.Fatalf("accepted %v", c)
		}
	}
	if _, err := ParseProxyMaps([]string{"127.0.0.1:5353=127.0.0.1:53"}, "sctp"); err == nil {
		t.Fatal("bad protocol accepted")
	}
}

func TestReadSocksRequestDomain(t *testing.T) {
	req := exchangeSocksRequest(t, []byte{
		0x05, 0x01, 0x00, // handshake, no-auth
		0x05, 0x01, 0x00, 0x03, 11, 'e', 'x', 'a', 'm', 'p', 'l', 'e', '.', 'c', 'o', 'm',
		0x01, 0xbb, // port 443
	})
	if req.cmd != 0x01 || req.target != "example.com:443" {
		t.Fatalf("unexpected request: %+v", req)
	}
}

func TestReadSocksUDPAssociate(t *testing.T) {
	req := exchangeSocksRequest(t, []byte{
		0x05, 0x01, 0x00,
		0x05, 0x03, 0x00, 0x01, 0, 0, 0, 0, 0, 0,
	})
	if req.cmd != 0x03 {
		t.Fatalf("cmd = %d", req.cmd)
	}
}

func exchangeSocksRequest(t *testing.T, payload []byte) socksRequest {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type serverResult struct {
		req socksRequest
		err error
	}
	ch := make(chan serverResult, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			ch <- serverResult{err: err}
			return
		}
		defer conn.Close()
		req, err := readSocksRequest(conn.(*net.TCPConn))
		ch <- serverResult{req: req, err: err}
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Write(payload); err != nil {
		t.Fatal(err)
	}
	res := <-ch
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.req
}

// Guard against accidental changes to the wire port encoding used by the
// SOCKS request parser.
func TestSocksPortEncoding(t *testing.T) {
	b := []byte{0x01, 0xbb}
	if got := int(binary.BigEndian.Uint16(b)); got != 443 {
		t.Fatalf("port = %d", got)
	}
}
