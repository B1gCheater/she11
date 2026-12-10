// Package commander implements the operator console: list, probe,
// interactive shells, exec and MCP mode.
package commander

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"she11/src/shared/dnsx"
	"she11/src/shared/frame"
	"she11/src/shared/gen"
	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

// Commander is the runtime console state.
type Commander struct {
	cfg     Config
	tlsCfg  *tls.Config
	timeout time.Duration
	// resv resolves relay hostnames with build-time DNS/DoH settings. Nil in
	// directly constructed test Commanders, which then use system DNS.
	resv *dnsx.Resolver
}

// New builds the commander.
func New(cfg Config) (*Commander, error) {
	cfg.Defaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	tcfg, err := transport.BuildPinnedClientTLS(gen.Config.ServerCertPEM)
	if err != nil {
		return nil, err
	}
	c := &Commander{cfg: cfg, tlsCfg: tcfg, timeout: 10 * time.Second}
	c.resv = &dnsx.Resolver{
		Plain:       gen.Config.DNS,
		DoH:         gen.Config.DoH,
		Timeout:     time.Duration(gen.Config.DNSTimeoutSec) * time.Second,
		AllowSystem: gen.Config.DNSAllowFallback,
	}
	if c.resv.Timeout <= 0 {
		c.resv.Timeout = 5 * time.Second
	}
	if cfg.General.Timeout > 0 {
		c.timeout = time.Duration(cfg.General.Timeout) * time.Second
	}
	return c, nil
}

// lookupNetIP resolves relay hostnames through the injected resolver, or the
// system resolver for Commanders built without one.
func (c *Commander) lookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if c.resv != nil {
		return c.resv.LookupNetIP(ctx, network, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

// liveConn is one authed server connection.
type liveConn struct {
	conn      transport.Conn
	ctl       *frame.Control
	ctlStream transport.Stream
	name      string
	// features are the relay features from hello_ack. They gate fields the
	// relay has to forward; an old relay silently drops unknown JSON fields,
	// so sending them blind would be data loss rather than an error.
	features map[string]bool
}

func (lc *liveConn) hasFeature(name string) bool {
	return lc != nil && lc.features[name]
}

// boundControl bounds a control exchange, including transports whose Stream
// does not expose deadlines. A timed-out connection is never reused.
func boundControl(lc *liveConn, timeout time.Duration) func() {
	if ds, ok := lc.ctlStream.(interface{ SetDeadline(time.Time) error }); ok {
		_ = ds.SetDeadline(time.Now().Add(timeout))
	}
	timer := time.AfterFunc(timeout, func() { _ = lc.conn.CloseWithError(0, "control timeout") })
	return func() {
		timer.Stop()
		if ds, ok := lc.ctlStream.(interface{ SetDeadline(time.Time) error }); ok {
			_ = ds.SetDeadline(time.Time{})
		}
	}
}

func (c *Commander) controlRequest(lc *liveConn, request string, payload interface{}, response string) (*proto.Envelope, error) {
	stop := boundControl(lc, c.timeout)
	defer stop()
	if err := lc.ctl.Send(request, payload); err != nil {
		return nil, fmt.Errorf("send %s: %w", request, err)
	}
	env, err := lc.ctl.Recv()
	if err != nil {
		return nil, fmt.Errorf("receive %s: %w", response, err)
	}
	if env.Type != response {
		return nil, fmt.Errorf("expected %s, got %s", response, env.Type)
	}
	return env, nil
}

// dialAuth connects to a server, does HELLO+AUTH. protoKind: "udp"|"tcp"|"auto".
//
// One deadline bounds the whole attempt: name resolution, every transport,
// every address-family group, and the application handshake. Without it,
// transport=auto plus prefer-* could multiply the configured timeout.
func (c *Commander) dialAuth(addr, password, protoKind string) (*liveConn, error) {
	protocol, err := transport.ParseIPProtocol(c.cfg.General.IPProtocol)
	if err != nil {
		return nil, err
	}
	protos := []string{protoKind}
	if protoKind == "auto" {
		protos = []string{"udp", "tcp"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	// The family plan is transport-independent: the same candidates are used
	// for QUIC and TLS/TCP, and transport preference remains the outer loop.
	groups, err := transport.DialGroupsWithLookup(ctx, addr, protocol, c.lookupNetIP)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, p := range protos {
		dialer, err := transport.NewDialer(p, c.tlsCfg)
		if err != nil {
			lastErr = err
			continue
		}
		for _, group := range groups {
			if ctx.Err() != nil {
				lastErr = ctx.Err()
				break
			}
			lc, fatal, err := c.dialGroup(ctx, dialer, group, password)
			if err != nil {
				lastErr = err
				if fatal {
					return nil, err
				}
				continue
			}
			return lc, nil
		}
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return nil, lastErr
}

// dialGroup races the addresses inside one family group. Groups themselves are
// tried in preference order by dialAuth. The result channel is unbuffered, so
// a losing candidate that completed authentication is closed by its sender
// after cancellation instead of being leaked.
func (c *Commander) dialGroup(ctx context.Context, dialer transport.Dialer, addrs []string, password string) (*liveConn, bool, error) {
	if len(addrs) == 0 {
		return nil, false, fmt.Errorf("no dial candidates")
	}
	if len(addrs) == 1 {
		return c.dialCandidate(ctx, dialer, addrs[0], password)
	}

	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		lc    *liveConn
		fatal bool
		err   error
	}
	ch := make(chan result)
	for _, addr := range addrs {
		go func(addr string) {
			lc, fatal, err := c.dialCandidate(gctx, dialer, addr, password)
			select {
			case ch <- result{lc: lc, fatal: fatal, err: err}:
			case <-gctx.Done():
				if lc != nil {
					_ = lc.conn.CloseWithError(0, "unused dial candidate")
				}
			}
		}(addr)
	}

	var lastErr error
	for range addrs {
		select {
		case r := <-ch:
			if r.err == nil && r.lc != nil {
				cancel()
				return r.lc, false, nil
			}
			if r.fatal {
				cancel()
				return nil, true, r.err
			}
			lastErr = r.err
		case <-gctx.Done():
			if lastErr == nil {
				lastErr = gctx.Err()
			}
			return nil, false, lastErr
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all dial candidates failed for %s", addrs[0])
	}
	return nil, false, lastErr
}

// dialCandidate dials one address and completes HELLO+AUTH. fatal is true only
// when the relay answered and rejected authentication: another family or
// transport cannot fix a bad password, so dialAuth stops immediately.
func (c *Commander) dialCandidate(ctx context.Context, dialer transport.Dialer, addr, password string) (*liveConn, bool, error) {
	conn, err := dialer.Dial(ctx, addr)
	if err != nil {
		return nil, false, err
	}
	stop := context.AfterFunc(ctx, func() {
		_ = conn.CloseWithError(0, "dial canceled")
	})
	defer stop()

	timeout := c.remaining(ctx)
	if timeout <= 0 {
		_ = conn.CloseWithError(0, "dial deadline exceeded")
		return nil, false, context.DeadlineExceeded
	}
	timer := time.AfterFunc(timeout, func() {
		_ = conn.CloseWithError(0, "handshake timeout")
	})
	defer timer.Stop()

	st, err := conn.OpenStream()
	if err != nil {
		_ = conn.CloseWithError(0, "open control stream")
		return nil, false, err
	}
	if ds, ok := st.(interface{ SetDeadline(time.Time) error }); ok {
		_ = ds.SetDeadline(time.Now().Add(timeout))
	}
	lc, fatal, err := c.authConn(conn, st, password)
	if err != nil {
		_ = conn.CloseWithError(0, "handshake failed")
		return nil, fatal, err
	}
	if !timer.Stop() {
		_ = conn.CloseWithError(0, "handshake timeout")
		return nil, false, fmt.Errorf("handshake exceeded %s", timeout)
	}
	if ds, ok := st.(interface{ SetDeadline(time.Time) error }); ok {
		_ = ds.SetDeadline(time.Time{})
	}
	return lc, false, nil
}

// authConn performs the application handshake on an already-open control
// stream and returns a ready liveConn.
func (c *Commander) authConn(conn transport.Conn, st transport.Stream, password string) (*liveConn, bool, error) {
	ctl := frame.NewControl(st)
	if err := ctl.Send(proto.THello, proto.Hello{Role: "commander"}); err != nil {
		return nil, false, err
	}
	env, err := ctl.Recv()
	if err != nil {
		return nil, false, fmt.Errorf("server handshake failed: %w", err)
	}
	if env.Type != proto.THelloAck {
		return nil, false, fmt.Errorf("expected hello_ack, got %s", env.Type)
	}
	ack, err := proto.Decode[proto.HelloAck](env)
	if err != nil {
		return nil, false, fmt.Errorf("invalid hello_ack: %w", err)
	}
	if err := ctl.Send(proto.TAuth, proto.Auth{Password: password, Console: consoleID}); err != nil {
		return nil, false, err
	}
	env, err = ctl.Recv()
	if err != nil {
		return nil, false, fmt.Errorf("auth handshake failed: %w", err)
	}
	if env.Type != proto.TAuthResult {
		return nil, false, fmt.Errorf("expected auth_result, got %s", env.Type)
	}
	ar, err := proto.Decode[proto.AuthResult](env)
	if err != nil {
		return nil, false, fmt.Errorf("invalid auth_result: %w", err)
	}
	if !ar.OK {
		return nil, true, fmt.Errorf("auth failed: %s", ar.Reason)
	}
	features := make(map[string]bool, len(ack.Features))
	for _, f := range ack.Features {
		features[f] = true
	}
	return &liveConn{conn: conn, ctl: ctl, ctlStream: st, name: ack.ServerName, features: features}, false, nil
}

// remaining returns the handshake budget, capped by the shared deadline.
func (c *Commander) remaining(ctx context.Context) time.Duration {
	timeout := c.timeout
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < timeout {
			timeout = rem
		}
	}
	if timeout < 0 {
		return 0
	}
	return timeout
}

// ResolveSelector resolves one relay selector: a configured [[server]] name,
// its addr, or an inline PASS:ADDR. Empty returns nil, nil.
func (c *Commander) ResolveSelector(selector string) ([]ServerConf, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return nil, nil
	}
	for _, s := range c.cfg.Servers {
		if s.Name == selector || s.Addr == selector {
			return []ServerConf{s}, nil
		}
	}
	if pass, addr, ok := strings.Cut(selector, ":"); ok && pass != "" && addr != "" {
		return []ServerConf{{Name: "s1", Addr: addr, Password: pass}}, nil
	}
	return nil, fmt.Errorf("server selector %q matches no [[server]] name/addr and is not PASS:ADDR", selector)
}

// ToolServers resolves the MCP per-call selector first, then [general] server,
// then every configured relay (legacy behavior).
func (c *Commander) ToolServers(arg string) ([]ServerConf, error) {
	if strings.TrimSpace(arg) != "" {
		servers, err := c.ResolveSelector(arg)
		if err != nil {
			return nil, err
		}
		if len(servers) > 0 {
			return servers, nil
		}
	}
	if strings.TrimSpace(c.cfg.General.Server) != "" {
		servers, err := c.ResolveSelector(c.cfg.General.Server)
		if err != nil {
			return nil, err
		}
		if len(servers) > 0 {
			return servers, nil
		}
	}
	return c.cfg.Servers, nil
}

// ResolveServers returns the effective CLI server list: inline PASS:ADDR or
// configured [[server]] names, then [general] server, then all config servers.
// CLI --server wins over the default.
func (c *Commander) ResolveServers(inline []string) []ServerConf {
	if len(inline) > 0 {
		var out []ServerConf
		for i, x := range inline {
			x = strings.TrimSpace(x)
			if pass, addr, ok := strings.Cut(x, ":"); ok {
				out = append(out, ServerConf{Name: fmt.Sprintf("s%d", i+1), Addr: addr, Password: pass})
				continue
			}
			// A token without a colon is an alias from she11_commander.toml.
			// Reuse the whole entry so the operator never has to retype the
			// password (and never leaks it into shell history).
			for _, s := range c.cfg.Servers {
				if s.Name == x {
					out = append(out, s)
					break
				}
			}
		}
		return out
	}
	if strings.TrimSpace(c.cfg.General.Server) != "" {
		if servers, err := c.ResolveSelector(c.cfg.General.Server); err == nil && len(servers) > 0 {
			return servers
		}
	}
	return c.cfg.Servers
}

// Connects to all servers concurrently, returning per-server results.
func (c *Commander) connectAll(servers []ServerConf, protoKind string) ([]*liveConn, []error) {
	conns := make([]*liveConn, len(servers))
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i := range servers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			kind := servers[i].EffectiveTransport(protoKind)
			lc, err := c.dialAuth(servers[i].Addr, servers[i].Password, kind)
			if err != nil {
				errs[i] = err
				return
			}
			conns[i] = lc
		}(i)
	}
	wg.Wait()
	return conns, errs
}

// probeServers counts a server as healthy only after an authenticated status RPC.
func (c *Commander) probeServers(servers []ServerConf) ([]checkRow, int) {
	conns, errs := c.connectAll(servers, c.cfg.General.Transport)
	reachable := 0
	rows := make([]checkRow, len(servers))
	var wg sync.WaitGroup
	for i := range servers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rows[i] = checkRow{name: servers[i].Name, addr: servers[i].Addr, status: "error"}
			lc := conns[i]
			if lc == nil {
				if errs[i] != nil {
					rows[i].status = errs[i].Error()
				}
				return
			}
			defer lc.conn.CloseWithError(0, "done")
			env, err := c.controlRequest(lc, proto.TServerInfoReq, proto.ServerInfoReq{}, proto.TServerInfo)
			if err != nil {
				rows[i].status = err.Error()
				return
			}
			info, err := proto.Decode[proto.ServerInfo](env)
			if err != nil {
				rows[i].status = "invalid server_info: " + err.Error()
				return
			}
			rows[i].status, rows[i].clients, rows[i].uptime = "ok", info.ClientCount, info.UptimeSec
		}(i)
	}
	wg.Wait()
	for _, row := range rows {
		if row.status == "ok" {
			reachable++
		}
	}
	return rows, reachable
}

// renderCheckText lays out probe rows in the same pipe-separated style as
// --list-client. The STATUS column carries only the short ok/error mark so
// a long error message cannot blow up the layout; the full error text of
// every failed relay prints below the table, one line each, mirroring the
// "server error:" lines of list-client.
func renderCheckText(rows []checkRow, reachable, total int) string {
	cells := make([][]string, 0, len(rows))
	var failed []checkRow
	for _, r := range rows {
		if r.status == "ok" {
			cells = append(cells, []string{r.name, r.addr, r.status,
				fmt.Sprintf("%d", r.clients), fmt.Sprintf("%ds", r.uptime)})
			continue
		}
		failed = append(failed, r)
		// Clients and uptime are unknown (not zero) on a failed probe.
		cells = append(cells, []string{r.name, r.addr, "error", "-", "-"})
	}
	table, _ := renderTable(
		[]string{"SERVER", "ADDR", "STATUS", "CLIENTS", "UPTIME"},
		cells,
		[]int{28, 32, 10, 10, 12},
		stdoutWidth(),
	)
	var b strings.Builder
	b.WriteString(table)
	fmt.Fprintf(&b, "%d of %d reachable\n", reachable, total)
	for _, r := range failed {
		fmt.Fprintf(&b, "server error: %s (%s): %s\n", r.name, r.addr, r.status)
	}
	return b.String()
}

// CheckServer probes health of the given servers and prints a table.
func (c *Commander) CheckServer(servers []ServerConf, jsonOut bool) int {
	rows, reachable := c.probeServers(servers)
	if jsonOut {
		printJSONCheck(rows, reachable)
	} else {
		fmt.Print(renderCheckText(rows, reachable, len(servers)))
	}
	if reachable == 0 {
		return 3
	}
	return 0
}

type serverFailure struct {
	Name  string `json:"name"`
	Addr  string `json:"addr"`
	Error string `json:"error"`
}

type clientSnapshot struct {
	server  ServerConf
	lc      *liveConn
	clients []proto.ClientInfo
	err     error
}

func closeSnapshots(snapshots []clientSnapshot, keep *liveConn) {
	for _, snapshot := range snapshots {
		if snapshot.lc != nil && snapshot.lc != keep {
			_ = snapshot.lc.conn.CloseWithError(0, "done")
		}
	}
}

// clientSnapshots keeps successful connections open so selection and OPEN use
// the same authenticated relay. No command is replayed on a different relay.
func (c *Commander) clientSnapshots(servers []ServerConf, protoKind string) []clientSnapshot {
	if protoKind == "" {
		protoKind = c.cfg.General.Transport
	}
	conns, errs := c.connectAll(servers, protoKind)
	snapshots := make([]clientSnapshot, len(servers))
	var wg sync.WaitGroup
	for i := range servers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			snapshot := clientSnapshot{server: servers[i], lc: conns[i], err: errs[i]}
			defer func() { snapshots[i] = snapshot }()
			if snapshot.lc == nil {
				return
			}
			env, err := c.controlRequest(snapshot.lc, proto.TListClients, proto.ListClients{}, proto.TClientList)
			if err != nil {
				snapshot.err = err
				return
			}
			list, err := proto.Decode[proto.ClientList](env)
			if err != nil {
				snapshot.err = fmt.Errorf("invalid client_list: %w", err)
				return
			}
			snapshot.clients = list.Clients
		}(i)
	}
	wg.Wait()
	return snapshots
}

func mergeSnapshots(snapshots []clientSnapshot) ([]proto.ClientInfo, []serverFailure, error) {
	merged := make([]proto.ClientInfo, 0)
	failures := make([]serverFailure, 0)
	seen := map[string]bool{}
	succeeded := 0
	for _, snapshot := range snapshots {
		if snapshot.err != nil {
			failures = append(failures, serverFailure{snapshot.server.Name, snapshot.server.Addr, snapshot.err.Error()})
			continue
		}
		succeeded++
		for _, cl := range snapshot.clients {
			if !seen[cl.ID] {
				seen[cl.ID] = true
				merged = append(merged, cl)
				continue
			}
			// The same device can register through several relays; the union
			// of advertised caps is the honest view of what it supports.
			for i := range merged {
				if merged[i].ID == cl.ID {
					merged[i].Caps = unionStrings(merged[i].Caps, cl.Caps)
					break
				}
			}
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })
	if succeeded == 0 {
		if len(failures) == 0 {
			return merged, failures, codedErrorf(errCodeNoRelay, "no servers configured")
		}
		return merged, failures, codedErrorf(errCodeRelayDown, "no server roster available: %s", failureSummary(failures))
	}
	return merged, failures, nil
}

func failureSummary(failures []serverFailure) string {
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		parts = append(parts, fmt.Sprintf("%s (%s): %s", failure.Name, failure.Addr, failure.Error))
	}
	return strings.Join(parts, "; ")
}

// unionStrings appends values from b that a does not already contain.
func unionStrings(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]bool, len(a)+len(b))
	for _, s := range a {
		seen[s] = true
	}
	out := a
	for _, s := range b {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (c *Commander) queryClients(servers []ServerConf, protoKind string) ([]proto.ClientInfo, []serverFailure, error) {
	snapshots := c.clientSnapshots(servers, protoKind)
	defer closeSnapshots(snapshots, nil)
	return mergeSnapshots(snapshots)
}

// ListClients prints the merged client roster, including partial relay errors.
func (c *Commander) ListClients(servers []ServerConf, jsonOut bool) int {
	merged, failures, err := c.queryClients(servers, c.cfg.General.Transport)
	if jsonOut {
		printJSONClients(merged, failures, err)
	} else {
		rows := make([][]string, 0, len(merged))
		for _, cl := range merged {
			username := cl.Username
			if cl.OS == "windows" {
				if i := strings.LastIndexByte(username, '\\'); i >= 0 && i+1 < len(username) {
					username = username[i+1:]
				}
			}
			rows = append(rows, []string{cl.ID, cl.Hostname, username,
				cl.OS + "/" + cl.Arch, cl.Via, strings.Join(cl.Shells, ",")})
		}
		table, _ := renderTable(
			[]string{"ID", "HOSTNAME", "USER", "OS/ARCH", "VIA", "SHELLS"},
			rows,
			[]int{10, 28, 28, 16, 12, 36},
			stdoutWidth(),
		)
		fmt.Print(table)
		if len(merged) == 1 {
			fmt.Println("1 client")
		} else {
			fmt.Printf("%d clients\n", len(merged))
		}
		for _, failure := range failures {
			fmt.Printf("server error: %s (%s): %s\n", failure.Name, failure.Addr, failure.Error)
		}
		if err != nil {
			fmt.Printf("error: %s\n", err)
		}
	}
	if err != nil {
		return 3
	}
	return 0
}

// resolveClient maps a target against the whole deduplicated fleet, prioritizing
// an exact ID before aliases. Prefixes are never resolved one relay at a time.
func resolveClient(clients []proto.ClientInfo, target string) (string, error) {
	if target == "" {
		return "", codedErrorf(errCodeInvalidArgument, "client target is empty")
	}
	for _, cl := range clients {
		if cl.ID == target {
			return cl.ID, nil
		}
	}
	var cands []string
	for _, cl := range clients {
		if strings.HasPrefix(cl.ID, target) || cl.ObservedAddr == target || cl.Hostname == target {
			cands = append(cands, cl.ID)
		}
	}
	switch len(cands) {
	case 1:
		return cands[0], nil
	case 0:
		return "", codedErrorf(errCodeTargetNotFound, "no client matches %q", target)
	default:
		return "", codedErrorf(errCodeTargetAmbiguous, "ambiguous target %q: %s", target, strings.Join(cands, ", "))
	}
}

// pickTarget locates the requested client and retains its first configured
// healthy relay. Duplicate sightings of the same client are a single target.
func (c *Commander) pickTarget(servers []ServerConf, target, protoKind string) (*liveConn, string, error) {
	lc, id, _, err := c.pickTargetInfo(servers, target, protoKind)
	return lc, id, err
}

// pickTargetInfo also reports the target's advertised capabilities, which is
// what lets exec choose a backend without ever asking an old client to do
// something it would misinterpret.
func (c *Commander) pickTargetInfo(servers []ServerConf, target, protoKind string) (*liveConn, string, map[string]bool, error) {
	snapshots := c.clientSnapshots(servers, protoKind)
	clients, failures, err := mergeSnapshots(snapshots)
	if err != nil {
		closeSnapshots(snapshots, nil)
		return nil, "", nil, err
	}
	id, err := resolveClient(clients, target)
	if err != nil {
		closeSnapshots(snapshots, nil)
		if len(failures) > 0 {
			return nil, "", nil, fmt.Errorf("%w; unavailable servers: %s", err, failureSummary(failures))
		}
		return nil, "", nil, err
	}
	caps := map[string]bool{}
	for _, cl := range clients {
		if cl.ID == id {
			for _, cap := range cl.Caps {
				caps[cap] = true
			}
			break
		}
	}
	for _, snapshot := range snapshots {
		if snapshot.err != nil {
			continue
		}
		for _, cl := range snapshot.clients {
			if cl.ID == id {
				closeSnapshots(snapshots, snapshot.lc)
				return snapshot.lc, id, caps, nil
			}
		}
	}
	closeSnapshots(snapshots, nil)
	return nil, "", nil, codedErrorf(errCodeClientOffline, "no relay for client %q", id)
}

// waitFor reads control frames until one of the given types appears.
func waitFor(ctl *frame.Control, types ...string) (*proto.Envelope, error) {
	for {
		env, err := ctl.Recv()
		if err != nil {
			return nil, err
		}
		for _, t := range types {
			if env.Type == t {
				return env, nil
			}
		}
	}
}

// openSession performs OPEN and waits for the paired data stream.
// submittedOpenError marks an OPEN failure that occurred after the relay had
// already answered open_result. The relay only answers after the client sent
// session_accept, so the process may be running even though the commander
// failed to attach to its data stream. Such an attempt must never be labeled
// not_started / safe_to_retry by callers.
type submittedOpenError struct{ err error }

func (e *submittedOpenError) Error() string { return e.err.Error() }
func (e *submittedOpenError) Unwrap() error { return e.err }

func isSubmittedOpenError(err error) bool {
	var s *submittedOpenError
	return errors.As(err, &s)
}

func submittedOpen(err error) error { return &submittedOpenError{err: err} }

func (c *Commander) openSession(lc *liveConn, o proto.Open) (transport.Stream, string, error) {
	stm, res, err := c.openSessionResult(lc, o)
	if err != nil {
		return nil, "", err
	}
	return stm, res.SessionID, nil
}

// openSessionResult is openSession plus the OPEN_RESULT metadata. File
// transfers need the resolved kind/size that the client reports in
// session_accept; terminal sessions simply ignore the extra fields.
func (c *Commander) openSessionResult(lc *liveConn, o proto.Open) (transport.Stream, *proto.OpenResult, error) {
	// Accept in parallel with OPEN: the relay can open a data stream before
	// it has a result from the client.
	streamCh := make(chan struct {
		sid string
		stm transport.Stream
		err error
	})
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	stop := boundControl(lc, c.timeout)
	defer stop()
	go func() {
		stm, err := lc.conn.AcceptStream(ctx)
		var sid string
		if err == nil {
			if ds, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = ds.SetReadDeadline(time.Now().Add(c.timeout))
			}
			var raw [8]byte
			_, err = io.ReadFull(stm, raw[:])
			if err != nil {
				_ = stm.Close()
			} else {
				sid = string(raw[:])
				if ds, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
					_ = ds.SetReadDeadline(time.Time{})
				}
			}
		}
		select {
		case streamCh <- struct {
			sid string
			stm transport.Stream
			err error
		}{sid, stm, err}:
		case <-ctx.Done():
			// Only a successfully accepted stream may be closed; a failed
			// AcceptStream returns nil and closing it would panic.
			if err == nil && stm != nil {
				_ = stm.Close()
			}
		}
	}()

	if err := lc.ctl.Send(proto.TOpen, o); err != nil {
		return nil, nil, err
	}
	env, err := waitFor(lc.ctl, proto.TOpenResult)
	if err != nil {
		// The result may have been lost after the client accepted OPEN.
		return nil, nil, submittedOpen(err)
	}
	res, err := proto.Decode[proto.OpenResult](env)
	if err != nil {
		return nil, nil, submittedOpen(fmt.Errorf("invalid open_result: %w", err))
	}
	if !res.OK {
		if res.Code == proto.CodeConnectFailed {
			// The relay allocates and sends the paired stream before asking
			// the client to dial. Drain that stream before reusing the relay
			// connection; otherwise the next OPEN can accept the stale stream.
			select {
			case p := <-streamCh:
				if p.err != nil {
					return nil, nil, submittedOpen(fmt.Errorf("drain rejected proxy stream: %w", p.err))
				}
				_ = p.stm.Close()
			case <-ctx.Done():
				return nil, nil, submittedOpen(fmt.Errorf("drain rejected proxy stream: %w", ctx.Err()))
			}
		}
		// A clean protocol rejection means nothing was started.
		return nil, nil, &openError{code: res.Code, reason: res.Reason}
	}
	if len(res.SessionID) != 8 {
		return nil, nil, submittedOpen(fmt.Errorf("invalid session id in open_result"))
	}
	// wait for the data stream
	select {
	case p := <-streamCh:
		if p.err != nil {
			return nil, nil, submittedOpen(fmt.Errorf("accept session stream: %w", p.err))
		}
		if p.sid == res.SessionID {
			return p.stm, &res, nil
		}
		_ = p.stm.Close()
		return nil, nil, submittedOpen(fmt.Errorf("session stream mismatch (%s != %s)", p.sid, res.SessionID))
	case <-ctx.Done():
		return nil, nil, submittedOpen(fmt.Errorf("timeout waiting for session stream"))
	}
}

// openError is a structured OPEN failure.
type openError struct {
	code   int
	reason string
}

func (e *openError) Error() string { return e.reason }
