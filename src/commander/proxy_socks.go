package commander

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"she11/src/shared/proto"
	"she11/src/shared/proxyproto"
	"she11/src/shared/socks5"
	"she11/src/shared/transport"
)

const socksHandshakeTimeout = 10 * time.Second

type socksRequest struct {
	cmd    byte
	target string
}

func (s *proxyServer) handleSocks(ctx context.Context, conn net.Conn) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	_ = tcp.SetDeadline(time.Now().Add(socksHandshakeTimeout))
	req, err := readSocksRequest(tcp)
	if err != nil {
		return
	}
	_ = tcp.SetDeadline(time.Time{})

	switch req.cmd {
	case socks5.CmdConnect:
		s.handleSocksConnect(ctx, tcp, req.target)
	case socks5.CmdUDPAssociate:
		s.handleSocksUDP(ctx, tcp)
	default:
		_ = writeSocksReply(tcp, socks5.RepCommandNotSupported, nil, 0)
	}
}

func readSocksRequest(rw *net.TCPConn) (socksRequest, error) {
	var req socksRequest
	var hdr [2]byte
	if _, err := io.ReadFull(rw, hdr[:]); err != nil {
		return req, err
	}
	if hdr[0] != socks5.Version {
		return req, fmt.Errorf("socks5: unsupported version %d", hdr[0])
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(rw, methods); err != nil {
		return req, err
	}
	noAuth := false
	for _, m := range methods {
		if m == 0x00 {
			noAuth = true
			break
		}
	}
	if !noAuth {
		_, _ = rw.Write([]byte{socks5.Version, 0xff})
		return req, fmt.Errorf("socks5: no no-auth method offered")
	}
	if _, err := rw.Write([]byte{socks5.Version, 0x00}); err != nil {
		return req, err
	}

	var head [4]byte
	if _, err := io.ReadFull(rw, head[:]); err != nil {
		return req, err
	}
	if head[0] != socks5.Version || head[2] != 0 {
		return req, fmt.Errorf("socks5: malformed request")
	}
	host, port, err := readSocksAddr(rw, head[3])
	if err != nil {
		return req, err
	}
	req.cmd = head[1]
	req.target = net.JoinHostPort(host, strconv.Itoa(port))
	return req, nil
}

func readSocksAddr(r io.Reader, atyp byte) (string, int, error) {
	var host string
	switch atyp {
	case socks5.AtypIPv4:
		b := make([]byte, net.IPv4len)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	case socks5.AtypIPv6:
		b := make([]byte, net.IPv6len)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	case socks5.AtypDomain:
		var n [1]byte
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return "", 0, err
		}
		if n[0] == 0 {
			return "", 0, fmt.Errorf("socks5: empty domain")
		}
		b := make([]byte, int(n[0]))
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = string(b)
	default:
		return "", 0, fmt.Errorf("socks5: unsupported address type %d", atyp)
	}
	var p [2]byte
	if _, err := io.ReadFull(r, p[:]); err != nil {
		return "", 0, err
	}
	return host, int(binary.BigEndian.Uint16(p[:])), nil
}

func writeSocksReply(w io.Writer, rep byte, ip net.IP, port int) error {
	b := []byte{socks5.Version, rep, 0x00}
	if ip4 := ip.To4(); ip4 != nil {
		b = append(b, socks5.AtypIPv4)
		b = append(b, ip4...)
	} else if ip16 := ip.To16(); ip16 != nil {
		b = append(b, socks5.AtypIPv6)
		b = append(b, ip16...)
	} else {
		b = append(b, socks5.AtypIPv4, 0, 0, 0, 0)
	}
	b = append(b, byte(port>>8), byte(port))
	_, err := w.Write(b)
	return err
}

func (s *proxyServer) handleSocksConnect(ctx context.Context, conn *net.TCPConn, target string) {
	stm, err := s.sess.open(ctx, proto.ModeTCP, target)
	if err != nil {
		log.Printf("proxy socks5 connect %s: %v", target, err)
		_ = writeSocksReply(conn, replyForOpenError(err), nil, 0)
		return
	}
	defer stm.Close()
	if err := writeSocksReply(conn, socks5.RepSuccess, nil, 0); err != nil {
		return
	}
	spliceProxy(conn, stm, s.idle)
}

func replyForOpenError(err error) byte {
	var oe *openError
	if errors.As(err, &oe) {
		switch oe.code {
		case proto.CodeConnectFailed:
			return socks5.RepConnectionRefused
		case proto.CodeClientOffline, proto.CodeTimeout:
			return socks5.RepHostUnreachable
		}
	}
	return socks5.RepGeneralFailure
}

func (s *proxyServer) handleSocksUDP(ctx context.Context, tcp *net.TCPConn) {
	stm, err := s.sess.open(ctx, proto.ModeUDP, "")
	if err != nil {
		log.Printf("proxy socks5 udp: %v", err)
		_ = writeSocksReply(tcp, replyForOpenError(err), nil, 0)
		return
	}
	defer stm.Close()

	localIP := tcp.LocalAddr().(*net.TCPAddr).IP
	if localIP == nil || localIP.IsUnspecified() {
		// Accepted TCP sockets normally carry the concrete interface IP,
		// but never advertise 0.0.0.0/:: in a SOCKS5 UDP reply.
		localIP = net.IPv4(127, 0, 0, 1)
	}
	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: localIP, Port: 0})
	if err != nil {
		_ = writeSocksReply(tcp, socks5.RepGeneralFailure, nil, 0)
		return
	}
	defer udp.Close()
	bound := udp.LocalAddr().(*net.UDPAddr)
	if err := writeSocksReply(tcp, socks5.RepSuccess, bound.IP, bound.Port); err != nil {
		return
	}

	assocCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The client may send nothing more on the TCP control connection. Any
	// read result means the association is over.
	go func() {
		buf := make([]byte, 1)
		for {
			if _, err := tcp.Read(buf); err != nil {
				cancel()
				return
			}
		}
	}()
	// Closing both pumps unblocks the UDP read and the stream read.
	go func() {
		<-assocCtx.Done()
		_ = udp.Close()
		_ = stm.Close()
	}()

	var writeMu sync.Mutex
	var addrMu sync.Mutex
	// Responses are routed back to the UDP source that sent the matching
	// target, not to whichever source sent the most recent datagram.
	sources := map[string]*net.UDPAddr{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer cancel()
		s.udpToStream(assocCtx, udp, stm, &writeMu, &addrMu, sources)
	}()
	go func() {
		defer wg.Done()
		defer cancel()
		s.streamToUDP(assocCtx, stm, udp, &addrMu, sources)
	}()
	wg.Wait()
}

func (s *proxyServer) udpToStream(ctx context.Context, udp *net.UDPConn, stm transport.Stream, writeMu *sync.Mutex, addrMu *sync.Mutex, sources map[string]*net.UDPAddr) {
	buf := make([]byte, 65535+512)
	for {
		n, addr, err := udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		data := buf[:n]
		h, err := socks5.ParseUDP(data)
		if err != nil {
			continue
		}
		addrMu.Lock()
		sources[h.Target()] = addr
		addrMu.Unlock()
		writeMu.Lock()
		werr := proxyproto.WriteFrame(stm, data)
		writeMu.Unlock()
		if werr != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
	}
}

func (s *proxyServer) streamToUDP(ctx context.Context, stm transport.Stream, udp *net.UDPConn, addrMu *sync.Mutex, sources map[string]*net.UDPAddr) {
	for {
		b, err := proxyproto.ReadFrame(stm)
		if err != nil {
			return
		}
		h, err := socks5.ParseUDP(b)
		if err != nil {
			continue
		}
		addrMu.Lock()
		addr := sources[h.Target()]
		addrMu.Unlock()
		if addr == nil {
			continue
		}
		_, _ = udp.WriteToUDP(b, addr)
		select {
		case <-ctx.Done():
			return
		default:
		}
	}
}
