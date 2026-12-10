package commander

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"she11/src/shared/proto"
	"she11/src/shared/proxyproto"
	"she11/src/shared/socks5"
	"she11/src/shared/transport"
)

const (
	staticUDPMaxPeers = 64
	staticUDPQueue    = 16
	staticUDPIdle     = time.Minute
	staticUDPWrite    = 10 * time.Second
)

// serveUDP forwards each local endpoint through a separate association. Each
// association has its own remote UDP socket, so replies need no request IDs or
// application-specific parsing, even when they arrive out of order.
func (s *proxyServer) serveUDP(ctx context.Context, conn *net.UDPConn, m ProxyMap) {
	s.serveUDPWithOpen(ctx, conn, m, func(ctx context.Context) (transport.Stream, error) {
		return s.sess.open(ctx, proto.ModeUDP, "")
	})
}

func (s *proxyServer) serveUDPWithOpen(ctx context.Context, conn *net.UDPConn, m ProxyMap, open func(context.Context) (transport.Stream, error)) {
	defer conn.Close()
	hdr, err := udpHeaderForTarget(m.Target)
	if err != nil {
		log.Printf("proxy udp forward %s: %v", m.Listen, err)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	var wg sync.WaitGroup
	defer func() {
		cancel()
		stop()
		_ = conn.Close()
		wg.Wait()
	}()
	idle := s.idle
	if idle <= 0 {
		idle = staticUDPIdle
	}

	var mu sync.Mutex
	peers := make(map[netip.AddrPort]chan []byte)
	header := socks5.AppendUDPHeader(nil, hdr)
	buf := make([]byte, 65535)
	for {
		n, addr, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil || ctx.Err() != nil {
			return
		}
		addr = netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
		mu.Lock()
		queue := peers[addr]
		if queue == nil && len(peers) < staticUDPMaxPeers && s.acquire() {
			queue = make(chan []byte, staticUDPQueue)
			peers[addr] = queue
			s.active.Add(1)
			wg.Go(func() {
				defer func() {
					mu.Lock()
					delete(peers, addr)
					s.active.Add(-1)
					s.release()
					mu.Unlock()
				}()
				if ctx.Err() != nil {
					return
				}
				stm, err := open(ctx)
				if err != nil {
					log.Printf("proxy udp forward %s: %v", m.Listen, err)
					return
				}
				forwardUDPFlow(ctx, conn, addr, stm, queue, idle)
			})
		}
		if queue != nil && len(queue) < cap(queue) {
			packet := make([]byte, len(header)+n)
			copy(packet, header)
			copy(packet[len(header):], buf[:n])
			queue <- packet
		}
		mu.Unlock()
	}
}

func forwardUDPFlow(ctx context.Context, conn *net.UDPConn, addr netip.AddrPort, stm transport.Stream, queue <-chan []byte, idle time.Duration) {
	replies := make(chan struct{}, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			b, err := proxyproto.ReadFrame(stm)
			if err != nil {
				return
			}
			h, err := socks5.ParseUDP(b)
			if err != nil {
				continue
			}
			if _, err := conn.WriteToUDPAddrPort(b[h.DataOffset:], addr); err != nil {
				return
			}
			select {
			case replies <- struct{}{}:
			default:
			}
		}
	}()
	interrupt := func() {
		_ = setReadDeadline(stm, time.Now())
		if d, ok := stm.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = d.SetWriteDeadline(time.Now())
		}
	}
	stop := context.AfterFunc(ctx, interrupt)
	defer func() {
		stop()
		interrupt()
		_ = stm.Close()
		<-readDone
	}()
	timer := time.NewTimer(idle)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-readDone:
			return
		case <-timer.C:
			return
		case <-replies:
			timer.Reset(idle)
		case b := <-queue:
			if d, ok := stm.(interface{ SetWriteDeadline(time.Time) error }); ok {
				_ = d.SetWriteDeadline(time.Now().Add(staticUDPWrite))
			}
			if ctx.Err() != nil || proxyproto.WriteFrame(stm, b) != nil {
				return
			}
			timer.Reset(idle)
		}
	}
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
