package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMatchCommanderLegacyPassword(t *testing.T) {
	var cfg Config
	cfg.Auth.CommanderPassword = "secret"
	s := &Server{cfg: cfg}

	alias, ok := s.matchCommander("secret")
	if !ok || alias != "legacy" {
		t.Fatalf("legacy match = (%q, %v), want (\"legacy\", true)", alias, ok)
	}
	for _, got := range []string{"", "wrong"} {
		if alias, ok := s.matchCommander(got); ok {
			t.Fatalf("matchCommander(%q) = (%q, true), want false", got, alias)
		}
	}
}

func TestMatchCommanderCredentialList(t *testing.T) {
	var cfg Config
	cfg.Auth.Commanders = []CommanderCredential{
		{Name: "tom", Password: "pw-tom"},
		{Name: "张三", Password: "pw-zhang"}, // UTF-8 alias
		{Name: "", Password: "pw-no-name"},
	}
	s := &Server{cfg: cfg}

	cases := map[string]string{
		"pw-tom":     "tom",
		"pw-zhang":   "张三",
		"pw-no-name": "unnamed",
	}
	for password, wantAlias := range cases {
		alias, ok := s.matchCommander(password)
		if !ok || alias != wantAlias {
			t.Fatalf("matchCommander(%q) = (%q, %v), want (%q, true)", password, alias, ok, wantAlias)
		}
	}
	for _, password := range []string{"", "pw-unknown"} {
		if alias, ok := s.matchCommander(password); ok {
			t.Fatalf("matchCommander(%q) = (%q, true), want false", password, alias)
		}
	}
}

func TestLoadTOMLCredentialList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.toml")
	doc := `[auth]
magic_list = ["fleet-magic"]
max_wrong_attempts = 1
wrong_ban_seconds = 1

[[auth.commander]]
name = "tom"
password = "one"

[[auth.commander]]
name = "张三"
password = "two"
`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTOML(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Auth.Commanders) != 2 {
		t.Fatalf("parsed %d credentials, want 2", len(cfg.Auth.Commanders))
	}
	s := &Server{cfg: *cfg}
	if alias, ok := s.matchCommander("two"); !ok || alias != "张三" {
		t.Fatalf("match = (%q, %v), want (\"张三\", true)", alias, ok)
	}
	if _, ok := s.matchCommander(""); ok {
		t.Fatal("empty password authenticated")
	}
}

func TestValidateAuth(t *testing.T) {
	var cfg Config
	if err := cfg.ValidateAuth(); err == nil {
		t.Fatal("empty credentials accepted")
	}

	cfg.Auth.CommanderPassword = "secret"
	if err := cfg.ValidateAuth(); err != nil {
		t.Fatalf("legacy password rejected: %v", err)
	}

	cfg.Auth.Commanders = []CommanderCredential{{Name: "tom", Password: ""}}
	if err := cfg.ValidateAuth(); err == nil {
		t.Fatal("empty password accepted")
	}

	cfg.Auth.Commanders = []CommanderCredential{
		{Name: "tom", Password: "same"},
		{Name: "john", Password: "same"},
	}
	if err := cfg.ValidateAuth(); err == nil {
		t.Fatal("duplicate password accepted")
	}

	cfg.Auth.Commanders = []CommanderCredential{
		{Name: "tom", Password: "one"},
		{Name: "张三", Password: "two"},
	}
	if err := cfg.ValidateAuth(); err != nil {
		t.Fatalf("UTF-8 alias rejected: %v", err)
	}
	if creds := cfg.CommanderCredentials(); len(creds) != 2 || creds[1].Name != "张三" {
		t.Fatalf("credentials = %+v", creds)
	}
}
