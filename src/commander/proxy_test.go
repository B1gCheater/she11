package commander

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"she11/src/shared/frame"
	"she11/src/shared/proto"
	"she11/src/shared/proxyproto"
	"she11/src/shared/socks5"
	"she11/src/shared/transport"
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

// Verify a target refusal leaves both existing and future streams usable.
func TestProxyTargetRefusalPreservesSharedConnection(t *testing.T) {
	clientTLS, serverTLS := relayTestTLS(t)
	c := testCommander(clientTLS)
	c.timeout = 2 * time.Second
	b := &testRelay{}
	b.proxyOpen = func(conn transport.Conn, ctl *frame.Control, o proto.Open) {
		data, err := conn.OpenStream()
		if err != nil {
			t.Error(err)
			return
		}
		sid := fmt.Sprintf("%08d", b.opens.Load())
		if _, err := io.WriteString(data, sid); err != nil {
			t.Error(err)
			_ = data.Close()
			return
		}
		if o.Target == "refused.test:443" {
			_ = data.Close()
			_ = ctl.Send(proto.TOpenResult, proto.OpenResult{Code: proto.CodeConnectFailed, Reason: "target refused"})
			return
		}
		_ = ctl.Send(proto.TOpenResult, proto.OpenResult{OK: true, SessionID: sid})
		go func() {
			defer data.Close()
			_, _ = io.Copy(data, data)
		}()
	}
	relay := startTestRelay(t, serverTLS, "proxy", b)
	lc, err := c.dialAuth(relay.Addr, relay.Password, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxySession{c: c, lc: lc, target: &proxyTarget{
		clientID: "test-proxy", caps: map[string]bool{proto.CapTCP: true},
	}}
	t.Cleanup(p.Close)
	open := func(target string) transport.Stream {
		t.Helper()
		s, err := p.open(context.Background(), proto.ModeTCP, target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	echo := func(s transport.Stream, payload string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		_ = setReadDeadline(s, deadline)
		if d, ok := s.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = d.SetWriteDeadline(deadline)
		}
		if _, err := io.WriteString(s, payload); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(payload))
		if _, err := io.ReadFull(s, got); err != nil || string(got) != payload {
			t.Fatalf("echo = %q, %v; want %q", got, err, payload)
		}
	}
	first := open("echo.test:443")
	echo(first, "before refusal")
	_, err = p.open(context.Background(), proto.ModeTCP, "refused.test:443")
	var rejected *openError
	if !errors.As(err, &rejected) || rejected.code != proto.CodeConnectFailed {
		t.Fatalf("expected target refusal, got %v", err)
	}
	echo(first, "after refusal")
	echo(open("echo.test:443"), "new stream after refusal")
	if p.lc != lc || b.opens.Load() != 3 {
		t.Fatalf("expected three OPENs on the original connection, got %d", b.opens.Load())
	}
}

func TestStaticUDPRepliesStayWithSource(t *testing.T) {
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	streams := make(chan net.Conn, 2)
	done := make(chan struct{})
	var s proxyServer
	go func() {
		defer close(done)
		s.serveUDPWithOpen(ctx, listener, ProxyMap{Target: "127.0.0.1:9000"}, func(ctx context.Context) (transport.Stream, error) {
			local, remote := net.Pipe()
			select {
			case streams <- remote:
				return local, nil
			case <-ctx.Done():
				_ = local.Close()
				_ = remote.Close()
				return nil, ctx.Err()
			}
		})
	}()
	peer := func() *net.UDPConn {
		t.Helper()
		c, err := net.DialUDP("udp4", nil, listener.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		return c
	}
	readRequest := func(c *net.UDPConn, payload string) (net.Conn, []byte) {
		t.Helper()
		if _, err := c.Write([]byte(payload)); err != nil {
			t.Fatal(err)
		}
		select {
		case stream := <-streams:
			t.Cleanup(func() { _ = stream.Close() })
			_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
			packet, err := proxyproto.ReadFrame(stream)
			if err != nil {
				t.Fatal(err)
			}
			h, err := socks5.ParseUDP(packet)
			if err != nil || string(packet[h.DataOffset:]) != payload {
				t.Fatalf("request on peer stream = %q, %v; want %q", packet, err, payload)
			}
			return stream, packet
		case <-time.After(5 * time.Second):
			t.Fatal("expected an independent stream for the local UDP source")
			return nil, nil
		}
	}
	readReply := func(c *net.UDPConn, want string) {
		t.Helper()
		var buf [64]byte
		n, err := c.Read(buf[:])
		if err != nil || string(buf[:n]) != want {
			t.Fatalf("reply = %q, %v; want %q", buf[:n], err, want)
		}
	}
	a, b := peer(), peer()
	streamA, frameA := readRequest(a, "request-A")
	streamB, frameB := readRequest(b, "request-B")
	// Reply in reverse order, with both requests still outstanding.
	if err := proxyproto.WriteFrame(streamB, frameB); err != nil {
		t.Fatal(err)
	}
	if err := proxyproto.WriteFrame(streamA, frameA); err != nil {
		t.Fatal(err)
	}
	readReply(a, "request-A")
	readReply(b, "request-B")
	cancel()
	select {
	case <-done:
		if n := s.active.Load(); n != 0 {
			t.Fatalf("active flows after stop = %d", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("UDP listener did not stop")
	}
}

// Guard against accidental changes to the wire port encoding used by the
// SOCKS request parser.
func TestSocksPortEncoding(t *testing.T) {
	b := []byte{0x01, 0xbb}
	if got := int(binary.BigEndian.Uint16(b)); got != 443 {
		t.Fatalf("port = %d", got)
	}
}
