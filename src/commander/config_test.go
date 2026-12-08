package commander

import (
	"os"
	"path/filepath"
	"testing"

	"she11/src/shared/filetransfer"
)

func TestTransferZstdLevelConfig(t *testing.T) {
	var c Config
	c.Defaults()
	if c.Transfer.ZstdLevel != filetransfer.ZstdDefault {
		t.Fatalf("default zstd_level = %q, want %q", c.Transfer.ZstdLevel, filetransfer.ZstdDefault)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "commander.toml")
	doc := `[[server]]
name = "cloud"
addr = "127.0.0.1:3000"
password = "pw"

[transfer]
compress = "zstd"
zstd_level = "better"
`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTOML(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Transfer.ZstdLevel != "better" || cfg.Transfer.Compress != "zstd" {
		t.Fatalf("loaded transfer = %+v", cfg.Transfer)
	}

	bad := filepath.Join(dir, "bad.toml")
	doc = `[[server]]
name = "cloud"
addr = "127.0.0.1:3000"
password = "pw"

[transfer]
zstd_level = "ultra"
`
	if err := os.WriteFile(bad, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTOML(bad); err == nil {
		t.Fatal("invalid zstd_level accepted")
	}
}

func TestServerTransportOverride(t *testing.T) {
	if got := (ServerConf{Transport: "udp"}).EffectiveTransport("auto"); got != "udp" {
		t.Fatalf("override = %q, want udp", got)
	}
	if got := (ServerConf{}).EffectiveTransport("tcp"); got != "tcp" {
		t.Fatalf("inherit = %q, want tcp", got)
	}
}

func TestValidateServerTransport(t *testing.T) {
	var c Config
	c.Defaults()
	c.Servers = []ServerConf{
		{Name: "a", Transport: "udp"},
		{Name: "b", Transport: ""},
		{Name: "c", Transport: "auto"},
		{Name: "d", Transport: "tcp"},
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid transports rejected: %v", err)
	}
	c.Servers[0].Transport = "quic"
	if err := c.Validate(); err == nil {
		t.Fatal("invalid transport accepted")
	}
}

func TestServerTransportTOML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "commander.toml")
	doc := `[general]
transport = "auto"

[[server]]
name = "a"
addr = "a.example.com:3000"
password = "pw"
transport = "tcp"

[[server]]
name = "b"
addr = "b.example.com:3000"
password = "pw"
`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadTOML(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Servers) != 2 || c.Servers[0].Transport != "tcp" || c.Servers[1].Transport != "" {
		t.Fatalf("unexpected server transports: %+v", c.Servers)
	}
	if got := c.Servers[0].EffectiveTransport(c.General.Transport); got != "tcp" {
		t.Fatalf("effective transport = %q, want tcp", got)
	}
}
