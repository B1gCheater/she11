package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"she11/src/commander"
)

// runDeleteCommand implements `commander rm TARGET PATH`. There is no
// confirmation and no recursive flag: the operator specified the exact path.
func runDeleteCommand(argv []string) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		configPath string
		serverArgs string
		jsonOut    bool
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
	fs.IntVar(&timeoutSec, "timeout", 0, "")
	fs.StringVar(&ipProtocol, "ip-protocol", "", "")
	fs.BoolVar(&forceTCP, "tcp", false, "")
	fs.BoolVar(&forceUDP, "udp", false, "")
	if err := fs.Parse(argv); err != nil {
		return 2
	}

	// Flags may follow the positional arguments; the standard flag package
	// stops at the first one, so pick them up explicitly.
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
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "usage: commander rm [options] TARGET PATH")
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

	res, err := c.Delete(c.ResolveServers(parseInlineServers(serverArgs)), pos[0], pos[1],
		commander.DeleteOptions{ProtoKind: forceProto})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if jsonOut {
		b, _ := json.Marshal(res)
		fmt.Println(string(b))
	} else {
		fmt.Printf("deleted %s (%s)\n", res.Path, res.Kind)
	}
	return 0
}
