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
