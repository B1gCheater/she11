package commander

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

// ProxyMap is one local listener on the commander that forwards to a target
// reachable from the client. Proto is "tcp" or "udp"; empty means tcp so old
// configurations keep working.
type ProxyMap struct {
	Listen string `json:"listen"`
	Target string `json:"target"`
	Proto  string `json:"proto,omitempty"`
}

// ProxyOptions configures one long-running proxy process.
type ProxyOptions struct {
	Listen    string // SOCKS5 listener; empty disables it
	Maps      []ProxyMap
	MaxConns  int // per listener; 0 = unlimited
	Idle      time.Duration
	ProtoKind string
}

// ParseProxyMaps parses map values such as
// "127.0.0.1:1022=127.0.0.1:22,127.0.0.1:8443=127.0.0.1:443". proto is
// "tcp" or "udp".
func ParseProxyMaps(specs []string, proto string) ([]ProxyMap, error) {
	proto, err := normalizeProxyProto(proto)
	if err != nil {
		return nil, err
	}
	var out []ProxyMap
	seen := map[string]bool{}
	for _, spec := range specs {
		for _, part := range strings.Split(spec, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			listen, target, ok := strings.Cut(part, "=")
			if !ok {
				return nil, fmt.Errorf("proxy map %q: expected LISTEN=TARGET", part)
			}
			listen, target = strings.TrimSpace(listen), strings.TrimSpace(target)
			if err := validateListenAddr(listen); err != nil {
				return nil, fmt.Errorf("proxy map %q: %w", part, err)
			}
			if err := validateTargetAddr(target); err != nil {
				return nil, fmt.Errorf("proxy map %q: %w", part, err)
			}
			if seen[listen] {
				return nil, fmt.Errorf("proxy map: duplicate listen address %s", listen)
			}
			seen[listen] = true
			out = append(out, ProxyMap{Listen: listen, Target: target, Proto: proto})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one mapping is required")
	}
	return out, nil
}

func normalizeProxyProto(proto string) (string, error) {
	if proto == "" {
		return "tcp", nil
	}
	if proto != "tcp" && proto != "udp" {
		return "", fmt.Errorf("proxy protocol must be tcp or udp")
	}
	return proto, nil
}

func proxyMapProto(m ProxyMap) string {
	if m.Proto == "udp" {
		return "udp"
	}
	return "tcp"
}

func validateListenAddr(s string) error {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return err
	}
	if host == "" {
		return fmt.Errorf("listen host is required")
	}
	return validatePort(port)
}

func validateTargetAddr(s string) error {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return err
	}
	if host == "" {
		return fmt.Errorf("target host is required")
	}
	return validatePort(port)
}

func validatePort(port string) error {
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port must be 1..65535")
	}
	return nil
}

type proxyTarget struct {
	server   ServerConf
	clientID string
	caps     map[string]bool
}

// proxySession owns the single persistent commander connection used by every
// proxied connection. OPEN frames are serialized because openSessionResult
// waits for the next open_result on the shared control stream; the data
// streams themselves run concurrently.
type proxySession struct {
	c         *Commander
	servers   []ServerConf
	client    string
	protoKind string

	mu     sync.Mutex
	lc     *liveConn
	target *proxyTarget
}

func newProxySession(c *Commander, servers []ServerConf, client, protoKind string) (*proxySession, error) {
	p := &proxySession{c: c, servers: servers, client: client, protoKind: protoKind}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureLocked(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *proxySession) ensureLocked() error {
	if p.lc != nil && p.lc.conn.Context().Err() == nil {
		return nil
	}
	p.lc = nil
	target, err := p.c.resolveProxyTarget(p.servers, p.client, p.protoKind)
	if err != nil {
		return err
	}
	kind := p.protoKind
	if kind == "" {
		kind = p.c.cfg.General.Transport
	}
	lc, err := p.c.dialAuth(target.server.Addr, target.server.Password, target.server.EffectiveTransport(kind))
	if err != nil {
		return fmt.Errorf("relay %s: %w", target.server.Name, err)
	}
	if !lc.hasFeature(proto.FeatureProxy) {
		_ = lc.conn.CloseWithError(0, "relay lacks proxy support")
		return codedErrorf(errCodeCapability, "relay %q does not support proxies (upgrade the relay)", target.server.Name)
	}
	p.lc = lc
	p.target = target
	return nil
}

func (p *proxySession) checkCaps(mode string) error {
	switch mode {
	case proto.ModeTCP:
		if !p.target.caps[proto.CapTCP] {
			return codedErrorf(errCodeCapability, "client %q does not support TCP proxying (upgrade the client)", p.target.clientID)
		}
	case proto.ModeUDP:
		if !p.target.caps[proto.CapUDP] {
			return codedErrorf(errCodeCapability, "client %q does not support UDP proxying (upgrade the client)", p.target.clientID)
		}
	}
	return nil
}

// open reserves the persistent connection, opens one session and returns its
// data stream. The caller owns the stream; the connection stays open.
func (p *proxySession) open(ctx context.Context, mode, target string) (transport.Stream, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := p.ensureLocked(); err != nil {
			return nil, err
		}
		if err := p.checkCaps(mode); err != nil {
			return nil, err
		}
		stm, _, err := p.c.openSessionResult(p.lc, proto.Open{
			ClientID: p.target.clientID,
			Mode:     mode,
			Target:   target,
			Operator: "proxy",
		})
		if err == nil {
			return stm, nil
		}
		var rejected *openError
		if errors.As(err, &rejected) && rejected.code == proto.CodeConnectFailed {
			// A target dial failure is scoped to this OPEN. Existing data
			// streams still belong to the healthy relay connection.
			return nil, err
		}
		lastErr = err
		p.dropLocked()
		if !proxyRetryable(err) {
			break
		}
	}
	return nil, lastErr
}

func (p *proxySession) dropLocked() {
	if p.lc != nil {
		_ = p.lc.conn.CloseWithError(0, "proxy reconnect")
		p.lc = nil
	}
}

func (p *proxySession) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lc != nil {
		_ = p.lc.conn.CloseWithError(0, "proxy stopped")
		p.lc = nil
	}
}

func proxyRetryable(err error) bool {
	var oe *openError
	if errors.As(err, &oe) {
		switch oe.code {
		case proto.CodeClientOffline, proto.CodeServerBusy, proto.CodeTimeout:
			return true
		}
	}
	switch errCodeOf(err) {
	case errCodeClientOffline, errCodeRelayDown, errCodeOpenTimeout, errCodeLost:
		return true
	}
	return false
}

// resolveProxyTarget finds the client once and remembers which relay saw it.
func (c *Commander) resolveProxyTarget(servers []ServerConf, target, protoKind string) (*proxyTarget, error) {
	snapshots := c.clientSnapshots(servers, protoKind)
	defer closeSnapshots(snapshots, nil)
	clients, failures, err := mergeSnapshots(snapshots)
	if err != nil {
		return nil, err
	}
	id, err := resolveClient(clients, target)
	if err != nil {
		if len(failures) > 0 {
			return nil, fmt.Errorf("%w; unavailable servers: %s", err, failureSummary(failures))
		}
		return nil, err
	}
	for _, snapshot := range snapshots {
		if snapshot.err != nil {
			continue
		}
		for _, cl := range snapshot.clients {
			if cl.ID == id {
				// Use the capabilities of the exact sighting we will dial;
				// merging caps across relays can pass the gate against a
				// client that cannot proxy on the chosen one.
				caps := map[string]bool{}
				for _, cap := range cl.Caps {
					caps[cap] = true
				}
				return &proxyTarget{server: snapshot.server, clientID: id, caps: caps}, nil
			}
		}
	}
	return nil, codedErrorf(errCodeClientOffline, "no relay for client %q", id)
}

type proxyServer struct {
	sess   *proxySession
	max    int
	idle   time.Duration
	sem    chan struct{}
	active atomic.Int64
}

// ProxyStatus is the live state shown by the WebUI and printed by the CLI.
type ProxyStatus struct {
	ClientID    string     `json:"client_id"`
	Relay       string     `json:"relay,omitempty"`
	Socks       string     `json:"socks,omitempty"`
	Maps        []ProxyMap `json:"maps,omitempty"`
	Running     bool       `json:"running"`
	ActiveConns int64      `json:"active_conns"`
	Error       string     `json:"error,omitempty"`
}

// ProxyRunner is a started proxy that can be stopped and inspected. The CLI
// blocks on its context; the WebUI keeps it in a map.
type ProxyRunner struct {
	sess      *proxySession
	srv       *proxyServer
	listeners []net.Listener
	udpConns  []*net.UDPConn
	cancel    context.CancelFunc
	mu        sync.Mutex
	status    ProxyStatus
}

// StartProxy resolves the target, binds every listener and returns a runner.
// The target must be online at this point; a WebUI auto-start simply skips
// clients that are offline.
func (c *Commander) StartProxy(ctx context.Context, servers []ServerConf, client string, opts ProxyOptions) (*ProxyRunner, error) {
	if client == "" {
		return nil, fmt.Errorf("--client is required")
	}
	if opts.Listen == "" && len(opts.Maps) == 0 {
		return nil, fmt.Errorf("nothing to listen on: pass --listen and/or --tcp-map/--udp-map")
	}
	if opts.Listen != "" {
		if err := validateListenAddr(opts.Listen); err != nil {
			return nil, fmt.Errorf("socks5 listen: %w", err)
		}
	}
	needTCP, needUDP := false, false
	for i := range opts.Maps {
		protoName, err := normalizeProxyProto(opts.Maps[i].Proto)
		if err != nil {
			return nil, fmt.Errorf("forward %s: %w", opts.Maps[i].Listen, err)
		}
		opts.Maps[i].Proto = protoName
		if err := validateListenAddr(opts.Maps[i].Listen); err != nil {
			return nil, fmt.Errorf("%s forward %s: %w", protoName, opts.Maps[i].Listen, err)
		}
		if err := validateTargetAddr(opts.Maps[i].Target); err != nil {
			return nil, fmt.Errorf("%s forward %s: %w", protoName, opts.Maps[i].Listen, err)
		}
		if protoName == "udp" {
			needUDP = true
		} else {
			needTCP = true
		}
	}

	sess, err := newProxySession(c, servers, client, opts.ProtoKind)
	if err != nil {
		return nil, err
	}
	if needTCP && !sess.target.caps[proto.CapTCP] {
		sess.Close()
		return nil, codedErrorf(errCodeCapability, "client %q does not support TCP proxying (upgrade the client)", sess.target.clientID)
	}
	if needUDP && !sess.target.caps[proto.CapUDP] {
		sess.Close()
		return nil, codedErrorf(errCodeCapability, "client %q does not support UDP proxying (upgrade the client)", sess.target.clientID)
	}
	if opts.Listen != "" {
		if !sess.target.caps[proto.CapTCP] {
			log.Printf("warning: client %q lacks TCP proxy support; SOCKS5 CONNECT will fail", sess.target.clientID)
		}
		if !sess.target.caps[proto.CapUDP] {
			log.Printf("warning: client %q lacks UDP proxy support; SOCKS5 UDP ASSOCIATE will fail", sess.target.clientID)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	srv := &proxyServer{sess: sess, max: opts.MaxConns, idle: opts.Idle}
	if srv.max > 0 {
		srv.sem = make(chan struct{}, srv.max)
	}
	r := &ProxyRunner{
		sess:   sess,
		srv:    srv,
		cancel: cancel,
		status: ProxyStatus{
			ClientID: sess.target.clientID,
			Relay:    sess.target.server.Name,
			Running:  true,
		},
	}

	if opts.Listen != "" {
		ln, err := net.Listen("tcp", opts.Listen)
		if err != nil {
			r.abortStart()
			return nil, fmt.Errorf("socks5 listen %s: %w", opts.Listen, err)
		}
		r.listeners = append(r.listeners, ln)
		r.status.Socks = ln.Addr().String()
		warnNonLoopback(ln.Addr().String())
		go srv.serve(runCtx, ln, srv.handleSocks)
	}
	for _, m := range opts.Maps {
		if proxyMapProto(m) == "udp" {
			addr, err := net.ResolveUDPAddr("udp", m.Listen)
			if err != nil {
				r.abortStart()
				return nil, fmt.Errorf("udp forward listen %s: %w", m.Listen, err)
			}
			conn, err := net.ListenUDP("udp", addr)
			if err != nil {
				r.abortStart()
				return nil, fmt.Errorf("udp forward listen %s: %w", m.Listen, err)
			}
			r.udpConns = append(r.udpConns, conn)
			r.status.Maps = append(r.status.Maps, ProxyMap{
				Listen: conn.LocalAddr().String(), Target: m.Target, Proto: "udp",
			})
			warnNonLoopback(conn.LocalAddr().String())
			go srv.serveUDP(runCtx, conn, m)
			continue
		}
		ln, err := net.Listen("tcp", m.Listen)
		if err != nil {
			r.abortStart()
			return nil, fmt.Errorf("tcp forward listen %s: %w", m.Listen, err)
		}
		r.listeners = append(r.listeners, ln)
		r.status.Maps = append(r.status.Maps, ProxyMap{
			Listen: ln.Addr().String(), Target: m.Target, Proto: "tcp",
		})
		warnNonLoopback(ln.Addr().String())
		target := m.Target
		go srv.serve(runCtx, ln, func(ctx context.Context, conn net.Conn) {
			srv.handleForward(ctx, conn, target)
		})
	}
	return r, nil
}

func (r *ProxyRunner) abortStart() {
	for _, ln := range r.listeners {
		_ = ln.Close()
	}
	for _, conn := range r.udpConns {
		_ = conn.Close()
	}
	r.cancel()
	r.sess.Close()
	r.mu.Lock()
	r.status.Running = false
	r.mu.Unlock()
}

// Status returns a snapshot with the live connection count.
func (r *ProxyRunner) Status() ProxyStatus {
	r.mu.Lock()
	st := r.status
	r.mu.Unlock()
	st.ActiveConns = r.srv.active.Load()
	return st
}

// Stop closes the listeners and the persistent relay connection. Active
// copies fail and unwind on their own.
func (r *ProxyRunner) Stop() {
	r.mu.Lock()
	if !r.status.Running {
		r.mu.Unlock()
		return
	}
	r.status.Running = false
	r.mu.Unlock()
	r.cancel()
	for _, ln := range r.listeners {
		_ = ln.Close()
	}
	for _, conn := range r.udpConns {
		_ = conn.Close()
	}
	r.sess.Close()
}

// RunProxy is the CLI entry point: start, print the effective addresses and
// block until the context is cancelled.
func (c *Commander) RunProxy(ctx context.Context, servers []ServerConf, client string, opts ProxyOptions) error {
	r, err := c.StartProxy(ctx, servers, client, opts)
	if err != nil {
		return err
	}
	st := r.Status()
	if st.Socks != "" {
		fmt.Printf("proxy socks5 listening on %s via %s (relay %s)\n", st.Socks, st.ClientID, st.Relay)
	}
	for _, m := range st.Maps {
		fmt.Printf("proxy forward %s %s -> %s via %s (relay %s)\n",
			strings.ToUpper(proxyMapProto(m)), m.Listen, m.Target, st.ClientID, st.Relay)
	}
	<-ctx.Done()
	r.Stop()
	return nil
}

func (s *proxyServer) acquire() bool {
	if s.max <= 0 {
		return true
	}
	select {
	case s.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *proxyServer) release() {
	if s.max > 0 {
		<-s.sem
	}
}

func (s *proxyServer) serve(ctx context.Context, ln net.Listener, handle func(context.Context, net.Conn)) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return
		}
		if !s.acquire() {
			log.Printf("proxy: connection limit reached on %s", ln.Addr())
			_ = conn.Close()
			continue
		}
		s.active.Add(1)
		go func() {
			defer s.active.Add(-1)
			defer s.release()
			defer conn.Close()
			handle(ctx, conn)
		}()
	}
}

func (s *proxyServer) handleForward(ctx context.Context, conn net.Conn, target string) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	stm, err := s.sess.open(ctx, proto.ModeTCP, target)
	if err != nil {
		log.Printf("proxy forward %s: %v", target, err)
		return
	}
	defer stm.Close()
	spliceProxy(tcp, stm, s.idle)
}

// spliceProxy copies both directions and preserves half-close. The relay is
// told (through its proxy feature) to keep the surviving direction alive.
func spliceProxy(conn *net.TCPConn, stm transport.Stream, idle time.Duration) {
	done := make(chan error, 2)
	go func() {
		_, err := copyProxy(stm, conn, idle)
		if err == nil {
			_ = stm.Close()
		} else {
			_ = conn.Close()
			_ = stm.Close()
		}
		done <- err
	}()
	go func() {
		_, err := copyProxy(conn, stm, idle)
		if err == nil {
			_ = conn.CloseWrite()
		} else {
			_ = conn.Close()
			_ = stm.Close()
		}
		done <- err
	}()
	<-done
	<-done
}

func copyProxy(dst io.Writer, src io.Reader, idle time.Duration) (int64, error) {
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if idle > 0 {
			_ = setReadDeadline(src, time.Now().Add(idle))
		}
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

func setReadDeadline(v interface{}, t time.Time) error {
	if d, ok := v.(interface{ SetReadDeadline(time.Time) error }); ok {
		return d.SetReadDeadline(t)
	}
	return nil
}

// warnNonLoopback prints a warning when a listener is reachable from outside
// the loopback interface. There is no flag to suppress it: the bind address
// already says what the operator wants.
func warnNonLoopback(addr string) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return
	}
	exposed := true
	if host == "" {
		exposed = true
	} else if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		exposed = !ip.IsLoopback()
	} else if strings.EqualFold(host, "localhost") {
		exposed = false
	}
	if exposed {
		fmt.Fprintf(os.Stderr, "warning: listening on %s is reachable from your network\n", addr)
	}
}
