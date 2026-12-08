package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"she11/src/commander"
	"she11/src/shared/proto"
)

// runOpsCommand implements md / rn / cp / mv. A destination that already
// exists is refused unless --overwrite is given.
func runOpsCommand(kind string, argv []string) int {
	fs := flag.NewFlagSet(kind, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		configPath string
		serverArgs string
		jsonOut    bool
		overwrite  bool
		timeoutSec int
		ipProtocol string
		forceTCP   bool
		forceUDP   bool
	)
	fs.StringVar(&configPath, "c", "", "")
	fs.StringVar(&configPath, "config", "", "")
	fs.StringVar(&serverArgs, "server", "", "")
	fs.BoolVar(&jsonOut, "j", false, "")
	fs.BoolVar(&jsonOut, "json", false, "")
	fs.BoolVar(&overwrite, "overwrite", false, "")
	fs.IntVar(&timeoutSec, "timeout", 0, "")
	fs.StringVar(&ipProtocol, "ip-protocol", "", "")
	fs.BoolVar(&forceTCP, "tcp", false, "")
	fs.BoolVar(&forceUDP, "udp", false, "")
	if err := fs.Parse(argv); err != nil {
		return 2
	}

	pos := make([]string, 0, len(fs.Args()))
	rest := fs.Args()
	for i := 0; i < len(rest); i++ {
		switch {
		case rest[i] == "--":
			pos = append(pos, rest[i+1:]...)
			i = len(rest)
		case rest[i] == "-c" || rest[i] == "--config":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--config requires a value")
				return 2
			}
			i++
			configPath = rest[i]
		case rest[i] == "--server":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--server requires a value")
				return 2
			}
			i++
			serverArgs = rest[i]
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
		case rest[i] == "--ip-protocol":
			if i+1 >= len(rest) {
				fmt.Fprintln(os.Stderr, "--ip-protocol requires a value")
				return 2
			}
			i++
			ipProtocol = rest[i]
		case rest[i] == "--overwrite":
			overwrite = true
		case rest[i] == "--tcp":
			forceTCP = true
		case rest[i] == "--udp":
			forceUDP = true
		case rest[i] == "-j" || rest[i] == "--json":
			jsonOut = true
		default:
			pos = append(pos, rest[i])
		}
	}
	want := 3
	if kind == "md" {
		want = 2
	}
	if len(pos) != want {
		fmt.Fprintf(os.Stderr, "usage: commander %s [options] ID %s\n", kind, map[string]string{
			"md": "PATH", "rn": "OLD NEW", "cp": "SRC DST", "mv": "SRC DST",
		}[kind])
		return 2
	}
	if forceTCP && forceUDP {
		fmt.Fprintln(os.Stderr, "--tcp and --udp are mutually exclusive")
		return 2
	}
	forceProto := ""
	if forceTCP {
		forceProto = "tcp"
	} else if forceUDP {
		forceProto = "udp"
	}

	if configPath == "" {
		configPath = commander.DefaultConfigPath()
	}
	var cfg commander.Config
	if configPath != "" {
		c, err := commander.LoadTOML(configPath)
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

	modes := map[string]string{
		"md": proto.ModeFileMkdir, "rn": proto.ModeFileRename,
		"cp": proto.ModeFileCopy, "mv": proto.ModeFileMove,
	}
	src, dest := pos[1], ""
	if want == 3 {
		dest = pos[2]
	}
	res, err := c.FileOp(c.ResolveServers(parseInlineServers(serverArgs)), pos[0], src, dest, modes[kind],
		commander.FileOpsOptions{ProtoKind: forceProto, Overwrite: overwrite})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if jsonOut {
		b, _ := json.Marshal(res)
		fmt.Println(string(b))
	} else {
		fmt.Printf("%s %s (%s)\n", kind, res.Path, res.Kind)
	}
	return 0
}
