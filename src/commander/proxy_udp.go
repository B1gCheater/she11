package commander

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"

	"she11/src/shared/proto"
	"she11/src/shared/proxyproto"
	"she11/src/shared/socks5"
)

// serveUDP forwards one local UDP port to a fixed target on the client. The
// wire format is the same SOCKS5 UDP datagram used by UDP ASSOCIATE, so the
// client needs no extra mode. Responses are sent to the source of the most
// recent inbound datagram (a static UDP forward normally has one).
func (s *proxyServer) serveUDP(ctx context.Context, conn *net.UDPConn, m ProxyMap) {
	hdr, err := udpHeaderForTarget(m.Target)
	if err != nil {
		log.Printf("proxy udp forward %s: %v", m.Listen, err)
		_ = conn.Close()
		return
	}
	stm, err := s.sess.open(ctx, proto.ModeUDP, "")
	if err != nil {
		log.Printf("proxy udp forward %s: %v", m.Listen, err)
		_ = conn.Close()
		return
	}
	defer stm.Close()
	s.active.Add(1)
	defer s.active.Add(-1)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-runCtx.Done()
		_ = conn.Close()
		_ = stm.Close()
	}()

	var writeMu sync.Mutex
	var srcMu sync.Mutex
	var src *net.UDPAddr
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 65535)
		for {
			n, addr, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			srcMu.Lock()
			src = addr
			srcMu.Unlock()
			frame := socks5.AppendUDPHeader(make([]byte, 0, 3+len(hdr.HeaderBytes())+n), hdr)
			frame = append(frame, buf[:n]...)
			writeMu.Lock()
			werr := proxyproto.WriteFrame(stm, frame)
			writeMu.Unlock()
			if werr != nil {
				return
			}
		}
	}()

	go func() {
		defer wg.Done()
		defer cancel()
		for {
			b, err := proxyproto.ReadFrame(stm)
			if err != nil {
				return
			}
			h, err := socks5.ParseUDP(b)
			if err != nil {
				continue
			}
			srcMu.Lock()
			addr := src
			srcMu.Unlock()
			if addr == nil {
				continue
			}
			_, _ = conn.WriteToUDP(b[h.DataOffset:], addr)
		}
	}()
	wg.Wait()
}

func udpHeaderForTarget(target string) (socks5.UDPHeader, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return socks5.UDPHeader{}, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return socks5.UDPHeader{}, fmt.Errorf("invalid target port %q", portStr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		if host == "" {
			return socks5.UDPHeader{}, fmt.Errorf("target host is empty")
		}
		return socks5.UDPHeader{
			Atyp: socks5.AtypDomain, Addr: []byte(host), Host: host, Port: port,
		}, nil
	}
	if ip4 := ip.To4(); ip4 != nil {
		return socks5.UDPHeader{
			Atyp: socks5.AtypIPv4, Addr: ip4, Host: ip.String(), Port: port,
		}, nil
	}
	return socks5.UDPHeader{
		Atyp: socks5.AtypIPv6, Addr: ip.To16(), Host: ip.String(), Port: port,
	}, nil
}
