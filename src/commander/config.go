// Package commander implements the operator console.
package commander

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"

	"she11/src/shared/configpath"
	"she11/src/shared/filetransfer"
	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

// ServerConf is one server entry in she11_commander.toml.
type ServerConf struct {
	Name     string `toml:"name"`
	Addr     string `toml:"addr"`
	Password string `toml:"password"`
	// Transport optionally overrides [general] transport for this relay:
	// "auto", "udp" or "tcp". Empty inherits the global setting.
	Transport string `toml:"transport"`
}

// Config mirrors demo/05_she11_commander.toml.
type Config struct {
	General struct {
		ShellType  string `toml:"shell_type"`
		Transport  string `toml:"transport"`
		IPProtocol string `toml:"ip_protocol"`
		Timeout    int    `toml:"timeout"`
		JSON       bool   `toml:"json"`
		// Server is the default relay selector: a [[server]] name, an addr, or
		// an inline PASS:ADDR. Empty keeps the legacy "all relays, config
		// order" behavior. Per-invocation CLI --server and the MCP "server"
		// tool argument override it.
		Server string `toml:"server"`
	} `toml:"general"`
	Servers  []ServerConf `toml:"server"`
	Transfer struct {
		Compress    string `toml:"compress"`     // none | zstd | gzip
		ZstdLevel   string `toml:"zstd_level"`   // fastest | default | better | best
		IdleTimeout int    `toml:"idle_timeout"` // seconds without bytes before abort
		MaxSize     int64  `toml:"max_size"`     // bytes, 0 = unlimited
		Rate        int64  `toml:"rate"`         // bytes per second, 0 = unlimited
		Preserve    bool   `toml:"preserve"`     // keep mode + mtime
		Symlinks    string `toml:"symlinks"`     // skip | keep
	} `toml:"transfer"`
	MCP struct {
		Mode   string `toml:"mode"` // off | stdio | http
		Listen string `toml:"listen"`
		Token  string `toml:"token"`
	} `toml:"mcp"`

	// preserveSet records whether transfer.preserve was present in the file, so
	// Defaults can tell "absent" (true) from an explicit false.
	preserveSet bool
}

// EffectiveTransport returns the transport a relay should be dialed with:
// its own override when set, otherwise the global default.
func (s ServerConf) EffectiveTransport(fallback string) string {
	if s.Transport != "" {
		return s.Transport
	}
	return fallback
}

// Defaults fills zero values.
func (c *Config) Defaults() {
	if c.General.ShellType == "" {
		c.General.ShellType = "default"
	}
	if c.General.Transport == "" {
		c.General.Transport = "auto"
	}
	if c.General.IPProtocol == "" {
		c.General.IPProtocol = string(transport.IPProtocolAuto)
	}
	if c.General.Timeout == 0 {
		c.General.Timeout = 10
	}
	if c.MCP.Listen == "" {
		c.MCP.Listen = "127.0.0.1:8899"
	}
	if c.Transfer.Compress == "" {
		c.Transfer.Compress = proto.CompressNone
	}
	if c.Transfer.ZstdLevel == "" {
		c.Transfer.ZstdLevel = filetransfer.ZstdDefault
	}
	if c.Transfer.IdleTimeout == 0 {
		c.Transfer.IdleTimeout = 300
	}
	if c.Transfer.Symlinks == "" {
		c.Transfer.Symlinks = "skip"
	}
	if !c.preserveSet {
		c.Transfer.Preserve = true
	}
}

// Validate rejects values that would fail only after a relay is contacted.
func (c *Config) Validate() error {
	if _, err := transport.ParseIPProtocol(c.General.IPProtocol); err != nil {
		return err
	}
	switch c.Transfer.Compress {
	case proto.CompressNone, proto.CompressZstd, proto.CompressGzip:
	default:
		return fmt.Errorf("transfer.compress must be none, zstd or gzip")
	}
	if _, err := filetransfer.ParseZstdLevel(c.Transfer.ZstdLevel); err != nil {
		return fmt.Errorf("transfer.zstd_level: %w", err)
	}
	for _, srv := range c.Servers {
		switch srv.Transport {
		case "", "auto", "udp", "tcp":
		default:
			return fmt.Errorf("server %q transport must be auto, udp or tcp (or empty to inherit general.transport)", srv.Name)
		}
	}
	switch c.Transfer.Symlinks {
	case "skip", "keep":
	default:
		return fmt.Errorf("transfer.symlinks must be skip or keep")
	}
	if c.Transfer.MaxSize < 0 {
		return fmt.Errorf("transfer.max_size must be >= 0")
	}
	if c.Transfer.Rate < 0 {
		return fmt.Errorf("transfer.rate must be >= 0")
	}
	if err := validateServerSelector(c.General.Server, c.Servers); err != nil {
		return err
	}
	return nil
}

// validateServerSelector accepts empty (no default), a configured relay
// name/addr, or an inline PASS:ADDR specification.
func validateServerSelector(selector string, servers []ServerConf) error {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return nil
	}
	for _, s := range servers {
		if s.Name == selector || s.Addr == selector {
			return nil
		}
	}
	if pass, addr, ok := strings.Cut(selector, ":"); ok && pass != "" && addr != "" {
		return nil
	}
	return fmt.Errorf("general.server %q must match a [[server]] name/addr or be PASS:ADDR", selector)
}

// LoadTOML reads the commander config.
func LoadTOML(path string) (*Config, error) {
	var c Config
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	c.preserveSet = md.IsDefined("transfer", "preserve")
	c.Defaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &c, nil
}

// DefaultConfigPath returns she11_commander.toml next to the binary, or in
// the working directory as a legacy fallback. Empty when neither exists.
func DefaultConfigPath() string {
	return configpath.DefaultTOML("she11_commander.toml")
}
