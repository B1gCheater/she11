package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"she11/src/commander"
)

const proxyUsage = `proxy - route local traffic through a client

usage:
  commander proxy socks5 --client ID --listen ADDR [options]
  commander proxy forward --client ID [--tcp-map SPEC] [--udp-map SPEC]

socks5 options:
  --listen ADDR              required, e.g. 127.0.0.1:1080

forward options:
  --tcp-map SPEC             TCP forwards, repeatable. Comma-separated
                             LISTEN=TARGET entries, e.g.
                             "127.0.0.1:1022=127.0.0.1:22,127.0.0.1:8443=127.0.0.1:443"
  --udp-map SPEC             UDP forwards, same syntax

common options:
  --client ID                target client (alias, id or hostname)
  -c, --config PATH          commander config
  --server NAME|PASS:ADDR    relay selection (same as other commands)
  --tcp | --udp              force the relay transport
  --ip-protocol MODE         relay address family preference
  --timeout SEC              relay/OPEN timeout
  --max-conns N              per-listener connection cap (default 128, 0 = off)
  --idle SEC                 close a proxied TCP connection after SEC idle
                             seconds (default 0 = never)
  -h, --help

notes:
  - Only SOCKS5 is provided; HTTP/HTTPS proxies are intentionally absent.
  - SOCKS5 UDP ASSOCIATE is always enabled on the socks5 listener.
  - Target hostnames are always resolved by the client with its own DNS.
  - Listening on a non-loopback address prints a warning but is allowed.

examples:
  commander proxy socks5 --client onccspco --listen 127.0.0.1:1080
  commander proxy forward --client onccspco \
    --tcp-map "127.0.0.1:1022=127.0.0.1:22,127.0.0.1:8443=127.0.0.1:443" \
    --udp-map "127.0.0.1:5353=127.0.0.1:53"
`

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// splitProxyArgs finds the socks5/forward token even when global flags appear
// before it. Flag values are skipped so a client called "forward" cannot be
// mistaken for the subcommand.
func splitProxyArgs(argv []string) (string, []string, bool) {
	takesValue := map[string]bool{
		"-c": true, "--config": true, "--timeout": true, "--ip-protocol": true,
		"--server": true, "--client": true, "--listen": true,
		"--tcp-map": true, "--udp-map": true, "--map": true,
		"--max-conns": true, "--idle": true,
	}
	help := false
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "socks5", "forward":
			rest := append(append([]string{}, argv[:i]...), argv[i+1:]...)
			return a, rest, true
		case "-h", "--help":
			help = true
		}
		if strings.HasPrefix(a, "-") {
			if strings.ContainsRune(a, '=') {
				continue
			}
			if takesValue[a] {
				i++
			}
		}
	}
	return "", nil, help
}

func runProxyCommand(argv []string) int {
	kind, rest, help := splitProxyArgs(argv)
	if kind == "" {
		fmt.Print(proxyUsage)
		if help {
			return 0
		}
		return 2
	}

	fs := flag.NewFlagSet("proxy "+kind, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		configPath string
		clientID   string
		serverArgs string
		timeoutSec int
		ipProtocol string
		forceTCP   bool
		forceUDP   bool
		listen     string
		maxConns   int
		idleSec    int
		helpFlag   bool
		tcpMaps    stringList
		udpMaps    stringList
	)
	fs.StringVar(&configPath, "c", "", "")
	fs.StringVar(&configPath, "config", "", "")
	fs.StringVar(&clientID, "client", "", "")
	fs.StringVar(&serverArgs, "server", "", "")
	fs.IntVar(&timeoutSec, "timeout", 0, "")
	fs.StringVar(&ipProtocol, "ip-protocol", "", "")
	fs.BoolVar(&forceTCP, "tcp", false, "")
	fs.BoolVar(&forceUDP, "udp", false, "")
	fs.IntVar(&maxConns, "max-conns", 128, "")
	fs.IntVar(&idleSec, "idle", 0, "")
	fs.BoolVar(&helpFlag, "h", false, "")
	fs.BoolVar(&helpFlag, "help", false, "")
	switch kind {
	case "socks5":
		fs.StringVar(&listen, "listen", "", "")
	case "forward":
		fs.Var(&tcpMaps, "tcp-map", "")
		fs.Var(&udpMaps, "udp-map", "")
		// Deprecated alias for the old single-protocol flag.
		fs.Var(&tcpMaps, "map", "")
	}
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	if helpFlag {
		fmt.Print(proxyUsage)
		return 0
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if clientID == "" {
		fmt.Fprintln(os.Stderr, "--client is required")
		return 2
	}
	if forceTCP && forceUDP {
		fmt.Fprintln(os.Stderr, "--tcp and --udp are mutually exclusive")
		return 2
	}
	if maxConns < 0 {
		fmt.Fprintln(os.Stderr, "--max-conns must be >= 0")
		return 2
	}
	if idleSec < 0 {
		fmt.Fprintln(os.Stderr, "--idle must be >= 0")
		return 2
	}
	var proxyMaps []commander.ProxyMap
	switch kind {
	case "socks5":
		if listen == "" {
			fmt.Fprintln(os.Stderr, "--listen is required for socks5")
			return 2
		}
		if err := validateListenHostPort(listen); err != nil {
			fmt.Fprintf(os.Stderr, "invalid --listen: %v\n", err)
			return 2
		}
	case "forward":
		var err error
		var tcpParsed, udpParsed []commander.ProxyMap
		if len(tcpMaps) > 0 {
			tcpParsed, err = commander.ParseProxyMaps(tcpMaps, "tcp")
			if err != nil {
				fmt.Fprintf(os.Stderr, "invalid --tcp-map: %v\n", err)
				return 2
			}
		}
		if len(udpMaps) > 0 {
			udpParsed, err = commander.ParseProxyMaps(udpMaps, "udp")
			if err != nil {
				fmt.Fprintf(os.Stderr, "invalid --udp-map: %v\n", err)
				return 2
			}
		}
		proxyMaps = append(tcpParsed, udpParsed...)
		if len(proxyMaps) == 0 {
			fmt.Fprintln(os.Stderr, "at least one --tcp-map or --udp-map is required")
			return 2
		}
	}

	cfgPath := configPath
	if cfgPath == "" {
		cfgPath = commander.DefaultConfigPath()
	}
	var cfg commander.Config
	if cfgPath != "" {
		c, err := commander.LoadTOML(cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
		cfg = *c
	}
	if timeoutSec > 0 {
		cfg.General.Timeout = timeoutSec
	}
	if ipProtocol != "" {
		cfg.General.IPProtocol = ipProtocol
	}
	cfg.Defaults()
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	c, err := commander.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	servers := c.ResolveServers(parseInlineServers(serverArgs))
	forceProto := ""
	if forceTCP {
		forceProto = "tcp"
	} else if forceUDP {
		forceProto = "udp"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := commander.ProxyOptions{
		Listen:    listen,
		Maps:      proxyMaps,
		MaxConns:  maxConns,
		Idle:      time.Duration(idleSec) * time.Second,
		ProtoKind: forceProto,
	}
	if err := c.RunProxy(ctx, servers, clientID, opts); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

func validateListenHostPort(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" {
		return fmt.Errorf("host is required, e.g. 127.0.0.1:1080")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port must be 1..65535")
	}
	return nil
}
