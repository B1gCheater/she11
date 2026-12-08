package commander

import (
	"testing"
)

func selectorTestCommander() *Commander {
	cfg := Config{}
	cfg.Defaults()
	cfg.Servers = []ServerConf{
		{Name: "fast", Addr: "fast.example.com:2079", Password: "fast-pass"},
		{Name: "cheap", Addr: "cheap.example.com:2079", Password: "cheap-pass"},
	}
	return &Commander{cfg: cfg}
}

func TestResolveSelector(t *testing.T) {
	c := selectorTestCommander()
	tests := []struct {
		name     string
		selector string
		wantName string
		wantAddr string
		wantErr  bool
	}{
		{"configured name", "fast", "fast", "fast.example.com:2079", false},
		{"configured addr", "cheap.example.com:2079", "cheap", "cheap.example.com:2079", false},
		{"inline pass:addr", "pw:other.example.com:2080", "s1", "other.example.com:2080", false},
		{"empty", "", "", "", false},
		{"unknown name", "nope", "", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.ResolveSelector(tc.selector)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.selector == "" {
				if len(got) != 0 {
					t.Fatalf("empty selector returned %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Name != tc.wantName || got[0].Addr != tc.wantAddr {
				t.Fatalf("selector %q = %+v", tc.selector, got)
			}
		})
	}
}

func TestToolServersPrecedence(t *testing.T) {
	c := selectorTestCommander()

	// No config default, no argument: every configured relay (legacy behavior).
	got, err := c.ToolServers("")
	if err != nil || len(got) != 2 {
		t.Fatalf("default = %+v, err = %v", got, err)
	}

	// Config default narrows the list.
	c.cfg.General.Server = "fast"
	got, err = c.ToolServers("")
	if err != nil || len(got) != 1 || got[0].Name != "fast" {
		t.Fatalf("general.server = %+v, err = %v", got, err)
	}

	// Per-call argument wins over the config default.
	got, err = c.ToolServers("cheap")
	if err != nil || len(got) != 1 || got[0].Name != "cheap" {
		t.Fatalf("per-call selector = %+v, err = %v", got, err)
	}

	// Inline PASS:ADDR also wins.
	got, err = c.ToolServers("pw:inline.example.com:2080")
	if err != nil || len(got) != 1 || got[0].Addr != "inline.example.com:2080" {
		t.Fatalf("inline selector = %+v, err = %v", got, err)
	}
}

func TestResolveServersUsesConfigDefault(t *testing.T) {
	c := selectorTestCommander()
	c.cfg.General.Server = "cheap"

	got := c.ResolveServers(nil)
	if len(got) != 1 || got[0].Name != "cheap" {
		t.Fatalf("config default = %+v", got)
	}
	// CLI --server always overrides the config default.
	got = c.ResolveServers([]string{"pw:cli.example.com:2079"})
	if len(got) != 1 || got[0].Addr != "cli.example.com:2079" {
		t.Fatalf("inline override = %+v", got)
	}
}

func TestConfigServerSelectorValidation(t *testing.T) {
	cfg := Config{}
	cfg.Defaults()
	cfg.Servers = []ServerConf{{Name: "fast", Addr: "fast.example.com:2079"}}

	for _, ok := range []string{"", "fast", "fast.example.com:2079", "pw:other.example.com:2079"} {
		cfg.General.Server = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(%q): %v", ok, err)
		}
	}
	cfg.General.Server = "unknown"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected an unknown selector to be rejected")
	}
}

func TestMCPServerArgCoverage(t *testing.T) {
	takesServer := map[string]bool{
		"check_server": true, "list_client": true, "exec": true, "start_shell": true,
		"file_get": true, "file_put": true, "file_stat": true, "file_list": true,
		"file_read": true, "file_delete": true,
		"file_mkdir": true, "file_rename": true, "file_copy": true, "file_move": true,
	}
	for _, tool := range mcpTools {
		name, _ := tool["name"].(string)
		schema, _ := tool["inputSchema"].(map[string]interface{})
		props, _ := schema["properties"].(map[string]interface{})
		_, has := props["server"]
		if takesServer[name] != has {
			t.Errorf("%s: server property present = %v, want %v", name, has, takesServer[name])
		}
	}
}

func TestValidateToolServerArg(t *testing.T) {
	c := selectorTestCommander()
	if err := c.validateToolServerArg("exec", map[string]interface{}{"server": "fast"}); err != nil {
		t.Fatalf("known selector: %v", err)
	}
	if err := c.validateToolServerArg("exec", map[string]interface{}{"server": "nope"}); err == nil {
		t.Fatal("unknown selector was accepted")
	}
	if err := c.validateToolServerArg("exec", map[string]interface{}{"server": ""}); err != nil {
		t.Fatalf("empty selector: %v", err)
	}
	// Session-bound tools ignore the argument entirely.
	if err := c.validateToolServerArg("shell_write", map[string]interface{}{"server": "nope"}); err != nil {
		t.Fatalf("shell_write: %v", err)
	}
}
