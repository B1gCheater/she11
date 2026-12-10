package client

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"she11/src/shared/frame"
	"she11/src/shared/proto"
	"she11/src/shared/proxyproto"
	"she11/src/shared/socks5"
	"she11/src/shared/transport"
)

const (
	// proxyDialTimeout is the total budget for DNS plus TCP dialing one
	// proxy target. The relay's proxy open timeout is larger.
	proxyDialTimeout = 20 * time.Second
	proxyUDPFlowIdle = 60 * time.Second
	proxyUDPFlowMax  = 128
)

// runTCPConnect dials one target on the client and splices it with the she11
// stream. Target hostnames are resolved here, with the client's own DNS, so
// the commander never sees a lookup.
func (c *Client) runTCPConnect(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	reject := func(reason string) {
		_ = ctl.Send(proto.TSessionReject, proto.SessionReject{
			SessionID: o.SessionID, Code: proto.CodeConnectFailed, Reason: reason})
		_ = stm.Close()
	}
	if o.Target == "" {
		reject("tcp proxy requires a target")
		return
	}
	conn, err := c.dialProxyTCP(state.ctx, o.Target)
	if err != nil {
		reject(fmt.Sprintf("connect %s: %v", o.Target, err))
		return
	}
	defer conn.Close()
	defer stm.Close()
	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{SessionID: o.SessionID, Kind: "stream"}); err != nil {
		return
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-state.ctx.Done():
			_ = conn.Close()
			_ = stm.Close()
		case <-done:
		}
	}()
	spliceTCP(conn, stm)
}

func (c *Client) dialProxyTCP(ctx context.Context, target string) (*net.TCPConn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, proxyDialTimeout)
	defer cancel()
	cands, err := c.candidatesCtx(dialCtx, target)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, cand := range cands {
		conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", cand)
		if err != nil {
			lastErr = err
			continue
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			return tcp, nil
		}
		_ = conn.Close()
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no address for %s", target)
	}
	return nil, lastErr
}

// spliceTCP copies both directions and preserves TCP half-close: when one
// side sends FIN the other direction keeps running until it also finishes.
func spliceTCP(conn *net.TCPConn, stm transport.Stream) {
	done := make(chan error, 2)
	go func() {
		_, err := io.Copy(stm, conn)
		if err == nil {
			_ = stm.Close() // half-close the commander direction
		}
		done <- err
	}()
	go func() {
		_, err := io.Copy(conn, stm)
		if err == nil {
			_ = conn.CloseWrite() // half-close the target direction
		}
		done <- err
	}()
	first := <-done
	if first != nil {
		// An error is not a half-close: unblock the other direction too.
		_ = conn.Close()
		_ = stm.Close()
	}
	<-done
}

// runUDPAssociate carries a SOCKS5 UDP association over the stream. Each
// datagram is length-prefixed and keeps its SOCKS5 UDP header; target UDP
// sockets are created lazily and expire after proxyUDPFlowIdle.
func (c *Client) runUDPAssociate(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{SessionID: o.SessionID, Kind: "stream"}); err != nil {
		_ = stm.Close()
		return
	}
	ctx, cancel := context.WithCancel(state.ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = stm.Close()
	}()

	var writeMu sync.Mutex
	var flowsMu sync.Mutex
	flows := map[string]*udpFlow{}
	closeFlows := func() {
		flowsMu.Lock()
		for key, f := range flows {
			_ = f.conn.Close()
			delete(flows, key)
		}
		flowsMu.Unlock()
	}
	defer closeFlows()

	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				flowsMu.Lock()
				for key, f := range flows {
					if now.Sub(time.Unix(0, f.last.Load())) > proxyUDPFlowIdle {
						_ = f.conn.Close()
						delete(flows, key)
					}
				}
				flowsMu.Unlock()
			}
		}
	}()

	for {
		b, err := proxyproto.ReadFrame(stm)
		if err != nil {
			return
		}
		h, err := socks5.ParseUDP(b)
		if err != nil {
			continue
		}
		key := string(h.HeaderBytes())
		flowsMu.Lock()
		f := flows[key]
		full := len(flows) >= proxyUDPFlowMax
		flowsMu.Unlock()
		if f == nil {
			if full {
				continue
			}
			// Resolve and dial outside flowsMu: a slow DNS lookup must not
			// stall the idle reaper or other flows.
			conn, derr := c.dialProxyUDP(ctx, h.Target())
			if derr != nil {
				continue
			}
			flowsMu.Lock()
			if existing := flows[key]; existing != nil {
				_ = conn.Close()
				f = existing
			} else {
				f = &udpFlow{conn: conn, hdr: h}
				flows[key] = f
				go c.readUDPFlow(ctx, stm, &writeMu, f, key, func(k string, flow *udpFlow) {
					flowsMu.Lock()
					if flows[k] == flow {
						delete(flows, k)
					}
					flowsMu.Unlock()
				})
			}
			flowsMu.Unlock()
		}
		if f != nil {
			f.last.Store(time.Now().UnixNano())
			_, _ = f.conn.Write(b[h.DataOffset:])
		}
	}
}

type udpFlow struct {
	conn *net.UDPConn
	hdr  socks5.UDPHeader
	last atomic.Int64
}

func (c *Client) dialProxyUDP(ctx context.Context, target string) (*net.UDPConn, error) {
	cands, err := c.candidatesCtx(ctx, target)
	if err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("no address for %s", target)
	}
	conn, err := net.Dial("udp", cands[0])
	if err != nil {
		return nil, err
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected UDP connection type")
	}
	return udp, nil
}

func (c *Client) readUDPFlow(ctx context.Context, stm transport.Stream, writeMu *sync.Mutex, f *udpFlow, key string, remove func(string, *udpFlow)) {
	defer remove(key, f)
	defer f.conn.Close()
	buf := make([]byte, 65535)
	for {
		n, err := f.conn.Read(buf)
		if err != nil {
			return
		}
		f.last.Store(time.Now().UnixNano())
		out := socks5.AppendUDPHeader(make([]byte, 0, 3+len(f.hdr.HeaderBytes())+n), f.hdr)
		out = append(out, buf[:n]...)
		writeMu.Lock()
		werr := proxyproto.WriteFrame(stm, out)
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
