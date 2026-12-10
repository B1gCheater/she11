// Command she11_commander is the operator console.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"she11/src/commander"
	"she11/src/shared/lock"
)

// mutexName is injected at build time by builder.py (--mutex).
var mutexName string

const usage = `commander - operator console

usage:
  commander [-c CONFIG] [options]
  commander [-c CONFIG] <command> [command options]

config:
  -c, --config PATH          (default lookup: ./she11_commander.toml)

global options:
  -j, --json                 machine-readable output
  --timeout SEC              operation timeout (default: 10)
  --ip-protocol MODE         relay address family: auto|ipv4|ipv6|
                             prefer-ipv4|prefer-ipv6 (default: config/auto)
  -h, --help

commands:
  --check-server [NAME|PASS:ADDR,...] probe server health
  --list-client [NAME|PASS:ADDR,...]  list clients
  --start-shell ID                   interactive shell
  --shell-type TYPE                  pwsh|powershell|cmd|fish|zsh|bash|sh|default
  --server NAME|PASS:ADDR,...        servers to use (NAME = [[server]] alias)
  --tcp | --udp                      force transport
  --exec TARGET CMD                  one-shot command
  --mcp {stdio|http}                 MCP server mode
  --webui                            local WebUI (127.0.0.1 only, human operation)
  --webui-port N                     override webui.port for this run
  --no-browser                       do not open the browser on startup

subcommands:
  download [options] ID REMOTE [LOCAL]   pull a file or directory
  upload   [options] ID LOCAL REMOTE     push a file or directory
  rm       [options] ID PATH            delete a file, symlink or directory tree
  md       [options] ID PATH            create a directory tree
  rn       [--overwrite] ID OLD NEW     rename a path on the client
  cp       [--overwrite] ID SRC DST     copy a file/tree locally on the client
  mv       [--overwrite] ID SRC DST     move a file/tree locally on the client
  proxy socks5|forward ...              route local traffic through a client
                                        (run "commander proxy -h" for details)

examples:
  commander --check-server
  commander --list-client "password:server.example.com:2077"
  commander --start-shell onccspco
  commander --exec onccspco "whoami"
  commander rm onccspco /tmp/old.log
  commander --mcp stdio
`

func main() {
	if name, idx := findTransferSubcommand(os.Args[1:]); name != "" {
		argv := append(append([]string{}, os.Args[1:1+idx]...), os.Args[2+idx:]...)
		if name == "proxy" {
			os.Exit(runProxyCommand(argv))
		}
		if name == "rm" {
			os.Exit(runDeleteCommand(argv))
		}
		if name == "md" || name == "rn" || name == "cp" || name == "mv" {
			os.Exit(runOpsCommand(name, argv))
		}
		os.Exit(runTransferCommand(name, argv))
	}
	fs := flag.NewFlagSet("she11_commander", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		configPath string
		jsonOut    bool
		timeoutSec int
		ipProtocol string
		help       bool

		checkServer bool
		listClient  bool
		checkInline string
		listInline  string
		startTarget string
		shellType   string
		serverArgs  string
		forceProto  string // "" | "udp" | "tcp"
		execMode    bool
		execTarget  string
		execCmd     string
		mcpMode     string
		mcpListen   string
		mcpToken    string
		webuiMode   bool
		webuiPort   int
		noBrowser   bool
	)
	fs.StringVar(&configPath, "c", "", "")
	fs.StringVar(&configPath, "config", "", "")
	fs.BoolVar(&jsonOut, "j", false, "")
	fs.BoolVar(&jsonOut, "json", false, "")
	fs.IntVar(&timeoutSec, "timeout", 0, "")
	fs.StringVar(&ipProtocol, "ip-protocol", "", "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")

	fs.BoolVar(&checkServer, "check-server", false, "")
	fs.BoolVar(&listClient, "list-client", false, "")
	fs.StringVar(&startTarget, "start-shell", "", "")
	fs.StringVar(&shellType, "shell-type", "", "")
	fs.StringVar(&serverArgs, "server", "", "")
	fs.BoolVar(&execMode, "exec", false, "exec one-shot command")
	fs.StringVar(&mcpMode, "mcp", "", "")
	fs.StringVar(&mcpListen, "mcp-listen", "", "")
	fs.StringVar(&mcpToken, "mcp-token", "", "")
	fs.BoolVar(&webuiMode, "webui", false, "")
	fs.IntVar(&webuiPort, "webui-port", 0, "")
	fs.BoolVar(&noBrowser, "no-browser", false, "")

	// --tcp/--udp handled via fs.Visit
	var forceTCP, forceUDP bool
	fs.BoolVar(&forceTCP, "tcp", false, "")
	fs.BoolVar(&forceUDP, "udp", false, "")

	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if help {
		fmt.Print(usage)
		os.Exit(0)
	}
	if forceTCP && forceUDP {
		fmt.Fprintln(os.Stderr, "--tcp and --udp are mutually exclusive")
		os.Exit(2)
	}
	if forceTCP {
		forceProto = "tcp"
	}
	if forceUDP {
		forceProto = "udp"
	}

	// Which flags were actually present is needed for mode detection and for
	// the --webui early branch (which must not read she11_commander.toml).
	present := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { present[f.Name] = true })

	if present["webui"] {
		for _, k := range []string{"check-server", "list-client", "start-shell", "exec", "mcp"} {
			if present[k] {
				fmt.Fprintf(os.Stderr, "--webui is mutually exclusive with --%s\n", k)
				os.Exit(2)
			}
		}
		if webuiPort < 0 || webuiPort > 65535 {
			fmt.Fprintln(os.Stderr, "--webui-port must be 0..65535")
			os.Exit(2)
		}
		var webuiCfg commander.Config
		webuiCfg.Defaults()
		base, err := commander.New(webuiCfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(2)
		}
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(2)
		}
		store, err := commander.NewWebUIStore(filepath.Dir(exe))
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(2)
		}
		ui := commander.NewWebUI(base, store, webuiPort, noBrowser)
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		go func() {
			<-sigCh
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = ui.Shutdown(ctx)
		}()
		if err := ui.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// positional leftovers: first token after --check-server/--list-client is
	// the inline PASS:ADDR list (optional)
	rest := fs.Args()
	if checkServer && len(rest) > 0 && rest[0] != "" && !strings.HasPrefix(rest[0], "-") {
		checkInline = rest[0]
		rest = rest[1:]
	}
	if listClient && len(rest) > 0 && rest[0] != "" && !strings.HasPrefix(rest[0], "-") {
		listInline = rest[0]
		rest = rest[1:]
	}
	if execMode {
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "--exec requires TARGET -- CMD")
			os.Exit(2)
		}
		execTarget = rest[0]
		if len(rest) >= 3 && rest[1] == "--" {
			execCmd = strings.Join(rest[2:], " ")
		} else if len(rest) >= 2 && strings.HasPrefix(rest[1], "--") {
			execCmd = strings.Join(rest[2:], " ")
		} else if len(rest) >= 2 {
			execCmd = strings.Join(rest[1:], " ")
		}
		if execCmd == "" {
			fmt.Fprintln(os.Stderr, "--exec requires a command after TARGET")
			os.Exit(2)
		}
	}

	// config resolution
	var cfg commander.Config
	cfgPath := configPath
	if cfgPath == "" {
		cfgPath = commander.DefaultConfigPath()
	}
	if cfgPath != "" {
		c, err := commander.LoadTOML(cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(2)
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

	c, err := commander.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}

	inline := func(s string) []string {
		if s == "" {
			return nil
		}
		parts := strings.Split(s, ",")
		var out []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		return out
	}

	// mutex (default off, compile-time injected)
	release, err := lock.Acquire(mutexName)
	if err == lock.ErrHeld {
		fmt.Fprintln(os.Stderr, "she11_commander: another instance is already running (mutex)")
		os.Exit(9)
	}
	defer release()

	if present["mcp"] && mcpMode == "" {
		mcpMode = "stdio"
	}
	if present["start-shell"] && startTarget == "" {
		fmt.Fprintln(os.Stderr, "--start-shell requires a TARGET (client id or ip:port)")
		os.Exit(2)
	}

	inlineOf := firstNonEmpty(checkInline, listInline, serverArgs)
	var code int
	switch {
	case checkServer:
		code = c.CheckServer(c.ResolveServers(inline(inlineOf)), jsonOut)
	case listClient:
		code = c.ListClients(c.ResolveServers(inline(inlineOf)), jsonOut)
	case startTarget != "":
		code = c.StartShell(c.ResolveServers(inline(serverArgs)), startTarget, shellType, forceProto)
	case execMode:
		code = c.Exec(c.ResolveServers(inline(serverArgs)), execTarget, shellType, execCmd, forceProto)
	case present["mcp"]:
		if mcpListen == "" {
			mcpListen = cfg.MCP.Listen
		}
		if mcpToken == "" {
			mcpToken = cfg.MCP.Token
		}
		code = c.MCP(mcpMode, mcpListen, mcpToken)
	default:
		fmt.Print(usage)
		code = 0
	}
	os.Exit(code)
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// transferUsage is the help for one file-transfer subcommand.
func transferUsage(kind string) string {
	if kind == "upload" {
		return `upload - push a local file or directory to a client

usage:
  commander upload [options] ID LOCAL REMOTE

LOCAL may be a file or a directory. A directory is always streamed as a tar
container (archiving gives a byte stream file boundaries); REMOTE becomes the
directory name on the client, and its contents are placed directly inside it.

options:
  --compress none|zstd|gzip   compress the stream (default: config/none)
  --overwrite                 overwrite existing destination files (merge)
  --max-size BYTES            size limit, 0 = unlimited (default: config)
  --rate BYTES                bytes per second, 0 = unlimited (default: config)
  -c, --config PATH           config file
  -j, --json                  machine-readable result
  --timeout SEC               connect/handshake timeout
  --ip-protocol MODE          auto|ipv4|ipv6|prefer-ipv4|prefer-ipv6
  --tcp | --udp               force transport
  --server NAME|PASS:ADDR,... servers to use (NAME = [[server]] alias)
  -h, --help
`
	}
	return `download - pull a file or directory from a client

usage:
  commander download [options] ID REMOTE [LOCAL]

LOCAL defaults to the base name of REMOTE. A remote directory is streamed as a
tar container and extracted while it arrives.

options:
  --compress none|zstd|gzip   compress the stream (default: config/none)
  --overwrite                 overwrite existing destination files (merge)
  --max-size BYTES            size limit, 0 = unlimited (default: config)
  --rate BYTES                bytes per second, 0 = unlimited (default: config)
  -c, --config PATH           config file
  -j, --json                  machine-readable result
  --timeout SEC               connect/handshake timeout
  --ip-protocol MODE          auto|ipv4|ipv6|prefer-ipv4|prefer-ipv6
  --tcp | --udp               force transport
  --server NAME|PASS:ADDR,... servers to use (NAME = [[server]] alias)
  -h, --help
`
}

// runTransferCommand parses and runs download/upload. Flags may appear before
// or after the positional arguments: the standard flag package stops at the
// first positional, so the trailing ones are scanned out of fs.Args().
func runTransferCommand(kind string, argv []string) int {
	fs := flag.NewFlagSet(kind, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		configPath string
		jsonOut    bool
		timeoutSec int
		ipProtocol string
		serverArgs string
		compress   string
		overwrite  bool
		maxSize    int64
		rate       int64
		rateSet    bool
		help       bool
		forceTCP   bool
		forceUDP   bool
	)
	fs.StringVar(&configPath, "c", "", "")
	fs.StringVar(&configPath, "config", "", "")
	fs.BoolVar(&jsonOut, "j", false, "")
	fs.BoolVar(&jsonOut, "json", false, "")
	fs.IntVar(&timeoutSec, "timeout", 0, "")
	fs.StringVar(&ipProtocol, "ip-protocol", "", "")
	fs.StringVar(&serverArgs, "server", "", "")
	fs.StringVar(&compress, "compress", "", "")
	fs.BoolVar(&overwrite, "overwrite", false, "")
	fs.Int64Var(&maxSize, "max-size", 0, "")
	fs.Int64Var(&rate, "rate", 0, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	fs.BoolVar(&forceTCP, "tcp", false, "")
	fs.BoolVar(&forceUDP, "udp", false, "")

	if err := fs.Parse(argv); err != nil {
		return 2
	}
	if help {
		fmt.Print(transferUsage(kind))
		return 0
	}
	// Ctrl-C/SIGTERM cancels the transfer gracefully: the stream and its
	// connection are closed, the receiver cleans up its temp file, and the
	// process exits 130 without waiting for the QUIC idle timeout.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "rate" {
			rateSet = true
		}
	})

	// Pick up transfer flags that followed the positional arguments.
	pos := make([]string, 0, len(fs.Args()))
	rest := fs.Args()
	for i := 0; i < len(rest); i++ {
		switch {
		case rest[i] == "--":
			pos = append(pos, rest[i+1:]...)
			i = len(rest)
		case rest[i] == "--overwrite":
			overwrite = true
		case rest[i] == "--compress":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--compress requires a value")
				return 2
			}
			i++
			compress = rest[i]
		case rest[i] == "--max-size":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--max-size requires a value")
				return 2
			}
			i++
			if _, err := fmt.Sscan(rest[i], &maxSize); err != nil || maxSize < 0 {
				fmt.Fprintln(os.Stderr, "--max-size must be a non-negative integer")
				return 2
			}
		case rest[i] == "--rate":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--rate requires a value")
				return 2
			}
			i++
			if _, err := fmt.Sscan(rest[i], &rate); err != nil || rate < 0 {
				fmt.Fprintln(os.Stderr, "--rate must be a non-negative integer")
				return 2
			}
			rateSet = true
		case strings.HasPrefix(rest[i], "--rate="):
			if _, err := fmt.Sscan(strings.TrimPrefix(rest[i], "--rate="), &rate); err != nil || rate < 0 {
				fmt.Fprintln(os.Stderr, "--rate must be a non-negative integer")
				return 2
			}
			rateSet = true
		case rest[i] == "-c" || rest[i] == "--config":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--config requires a value")
				return 2
			}
			i++
			configPath = rest[i]
		case strings.HasPrefix(rest[i], "--config="):
			configPath = strings.TrimPrefix(rest[i], "--config=")
		case strings.HasPrefix(rest[i], "-c="):
			configPath = strings.TrimPrefix(rest[i], "-c=")
		case rest[i] == "--timeout":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--timeout requires a value")
				return 2
			}
			i++
			if _, err := fmt.Sscan(rest[i], &timeoutSec); err != nil || timeoutSec < 0 {
				fmt.Fprintln(os.Stderr, "--timeout must be a non-negative integer")
				return 2
			}
		case strings.HasPrefix(rest[i], "--timeout="):
			if _, err := fmt.Sscan(strings.TrimPrefix(rest[i], "--timeout="), &timeoutSec); err != nil || timeoutSec < 0 {
				fmt.Fprintln(os.Stderr, "--timeout must be a non-negative integer")
				return 2
			}
		case rest[i] == "--ip-protocol":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--ip-protocol requires a value")
				return 2
			}
			i++
			ipProtocol = rest[i]
		case strings.HasPrefix(rest[i], "--ip-protocol="):
			ipProtocol = strings.TrimPrefix(rest[i], "--ip-protocol=")
		case rest[i] == "--server":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--server requires a value")
				return 2
			}
			i++
			serverArgs = rest[i]
		case strings.HasPrefix(rest[i], "--server="):
			serverArgs = strings.TrimPrefix(rest[i], "--server=")
		case rest[i] == "--tcp":
			forceTCP = true
		case rest[i] == "--udp":
			forceUDP = true
		case rest[i] == "-h" || rest[i] == "--help":
			help = true
		case rest[i] == "-j" || rest[i] == "--json":
			jsonOut = true
		default:
			pos = append(pos, rest[i])
		}
	}
	if help {
		fmt.Print(transferUsage(kind))
		return 0
	}
	if forceTCP && forceUDP {
		fmt.Fprintln(os.Stderr, "--tcp and --udp are mutually exclusive")
		return 2
	}
	forceProto := ""
	if forceTCP {
		forceProto = "tcp"
	}
	if forceUDP {
		forceProto = "udp"
	}
	var target, local, remote string
	switch kind {
	case "download":
		if len(pos) < 2 || len(pos) > 3 {
			fmt.Fprintln(os.Stderr, "usage: commander download [options] ID REMOTE [LOCAL]")
			return 2
		}
		target, remote = pos[0], pos[1]
		if len(pos) == 3 {
			local = pos[2]
		}
	case "upload":
		if len(pos) != 3 {
			fmt.Fprintln(os.Stderr, "usage: commander upload [options] ID LOCAL REMOTE")
			return 2
		}
		target, local, remote = pos[0], pos[1], pos[2]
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
	opts := commander.TransferOptions{
		Compress:  compress,
		Overwrite: overwrite,
		MaxSize:   maxSize,
		Rate:      rate,
		RateSet:   rateSet,
		JSON:      jsonOut,
		Context:   ctx,
		ProtoKind: forceProto,
	}
	if kind == "download" {
		return c.Download(servers, target, remote, local, opts)
	}
	return c.Upload(servers, target, local, remote, opts)
}

func parseInlineServers(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// findTransferSubcommand locates download/upload even when global flags appear
// before it. Flag values are skipped so a password like "upload" cannot be
// mistaken for the subcommand.
func findTransferSubcommand(args []string) (string, int) {
	takesValue := map[string]bool{
		"-c": true, "--config": true, "--timeout": true, "--ip-protocol": true,
		"--server": true, "--shell-type": true, "--mcp": true, "--mcp-listen": true,
		"--mcp-token": true, "--start-shell": true, "--compress": true, "--max-size": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return "", -1
		}
		if a == "download" || a == "upload" || a == "rm" || a == "md" || a == "rn" || a == "cp" || a == "mv" || a == "proxy" {
			return a, i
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
	return "", -1
}
