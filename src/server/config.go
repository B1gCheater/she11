// Package server implements she11_server: pure relay, registry, auth, audit.
package server

import (
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// ListenEntry is one listen socket ("both" proto is expanded by callers).
type ListenEntry struct {
	Proto string `toml:"proto"` // udp | tcp
	Addr  string `toml:"addr"`
}

// CommanderCredential is one accepted commander password. Name is a free-form
// UTF-8 alias used only for logging and maintenance (e.g. "tom", "zhang").
type CommanderCredential struct {
	Name     string `toml:"name"`
	Password string `toml:"password"`
}

// Config mirrors loadable demo/04_she11_server.toml (CLI flags build it too).
type Config struct {
	Identity struct {
		Name       string `toml:"name"`
		PublicAddr string `toml:"public_addr"`
	} `toml:"identity"`
	Listen struct {
		Client    []ListenEntry `toml:"client"`
		Commander []ListenEntry `toml:"commander"`
	} `toml:"listen"`
	TLS struct {
		Cert string `toml:"cert"`
		Key  string `toml:"key"`
	} `toml:"tls"`
	Auth struct {
		MagicList         []string              `toml:"magic_list"`
		CommanderPassword string                `toml:"commander_password"` // legacy: single password
		Commanders        []CommanderCredential `toml:"commander"`          // [[auth.commander]]
		MaxWrongAttempts  int                   `toml:"max_wrong_attempts"`
		WrongBanSeconds   int                   `toml:"wrong_ban_seconds"`
	} `toml:"auth"`
	Limits struct {
		MaxCommander      int `toml:"max_commander"`       // distinct operator consoles
		MaxCommanderConns int `toml:"max_commander_conns"` // raw commander sockets
		MaxClients        int `toml:"max_clients"`
		MaxSessionsTotal  int `toml:"max_sessions_total"`
		OpenShellTimeout  int `toml:"open_shell_timeout"`
	} `toml:"limits"`
	Log struct {
		Folder      string `toml:"folder"`
		Level       string `toml:"level"`
		DumpArchive *bool  `toml:"dump_archive"` // nil = enabled
	} `toml:"log"`
}

// CommanderCredentials returns every password this relay accepts. The legacy
// single-password field is folded in as an entry named "legacy" so existing
// configurations keep working without changes.
func (c *Config) CommanderCredentials() []CommanderCredential {
	if len(c.Auth.Commanders) > 0 {
		return c.Auth.Commanders
	}
	if c.Auth.CommanderPassword != "" {
		return []CommanderCredential{{Name: "legacy", Password: c.Auth.CommanderPassword}}
	}
	return nil
}

// ValidateAuth rejects configurations that would leave the relay unable to
// authenticate a commander, or ambiguous about which alias authenticated.
func (c *Config) ValidateAuth() error {
	creds := c.CommanderCredentials()
	if len(creds) == 0 {
		return fmt.Errorf("at least one commander password is required")
	}
	seen := make(map[string]bool, len(creds))
	for i, cred := range creds {
		if cred.Password == "" {
			return fmt.Errorf("commander credential %d (%q) has an empty password", i, cred.Name)
		}
		if seen[cred.Password] {
			return fmt.Errorf("commander credential %d (%q) reuses a password", i, cred.Name)
		}
		seen[cred.Password] = true
	}
	return nil
}

// Defaults fills zero values with defaults.
func (c *Config) Defaults() {
	if c.Auth.MaxWrongAttempts == 0 {
		c.Auth.MaxWrongAttempts = 3
	}
	if c.Auth.WrongBanSeconds == 0 {
		c.Auth.WrongBanSeconds = 60
	}
	if c.Limits.MaxClients == 0 {
		c.Limits.MaxClients = 2000
	}
	if c.Limits.OpenShellTimeout == 0 {
		c.Limits.OpenShellTimeout = 5
	}
	if c.Log.Level == "" {
		c.Log.Level = "info"
	}
	if c.Identity.Name == "" {
		if hn, err := os.Hostname(); err == nil {
			c.Identity.Name = hn
		} else {
			c.Identity.Name = "she11-server"
		}
	}
}

// DumpArchiveEnabled reports whether completed daily shell dumps should be
// archived into shell_dump/archive/*.tar.gz. Absent means enabled.
func (c *Config) DumpArchiveEnabled() bool {
	return c.Log.DumpArchive == nil || *c.Log.DumpArchive
}

// LoadTOML reads the config file (all defaults applied).
func LoadTOML(path string) (*Config, error) {
	var c Config
	if _, err := toml.DecodeFile(path, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	c.Defaults()
	if err := c.ValidateAuth(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// SplitList parses comma-separated listen/values lists.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
