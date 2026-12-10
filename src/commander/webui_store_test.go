package commander

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWebUIStoreAutoCreateDefault(t *testing.T) {
	dir := t.TempDir()
	s, err := NewWebUIStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Path() != filepath.Join(dir, "she11_webui.json") {
		t.Fatalf("unexpected path %q", s.Path())
	}
	raw, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatalf("default template not written: %v", err)
	}
	var got WebUIData
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.WebUI.Port != 18080 {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if len(got.Servers) != 0 || got.Clients == nil {
		t.Fatalf("servers must be empty array and clients an object: %s", raw)
	}
}

func TestWebUIStorePathIgnoresCWD(t *testing.T) {
	dir := t.TempDir()
	s, err := NewWebUIStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	got, err := NewWebUIStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path() != s.Path() {
		t.Fatalf("path changed with cwd: %q vs %q", got.Path(), s.Path())
	}
	if len(got.Snapshot().Servers) != 0 {
		t.Fatal("reload did not preserve empty server list")
	}
}

func TestWebUIStoreCRUDReload(t *testing.T) {
	dir := t.TempDir()
	s, err := NewWebUIStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.AddServer(WebUIServer{Name: "hk", Addr: "hk.example.com:2079", Password: "pw", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if id != "srv-1" {
		t.Fatalf("unexpected id %q", id)
	}
	if err := s.SetClientMeta("k7jfe5qf", WebUIClientMeta{Alias: "开发机", Tags: []string{"dev"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSettings(WebUIConfig{Port: 19090, Theme: "light"}, WebUIGeneral{Timeout: 20}, WebUITransfer{ZstdLevel: "best"}, WebUIEditor{}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateServer(id, WebUIServer{Name: "hk2", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateServer(id, WebUIServer{Password: "newpw", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewWebUIStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	d := reloaded.Snapshot()
	if d.WebUI.Port != 19090 || d.WebUI.Theme != "light" || d.General.Timeout != 20 {
		t.Fatalf("settings lost: %+v", d.WebUI)
	}
	if d.Transfer.ZstdLevel != "best" {
		t.Fatalf("zstd level lost: %+v", d.Transfer)
	}
	if len(d.Servers) != 1 || d.Servers[0].Name != "hk2" || d.Servers[0].Password != "newpw" || !d.Servers[0].Enabled {
		t.Fatalf("server lost: %+v", d.Servers)
	}
	if d.Clients["k7jfe5qf"].Alias != "开发机" {
		t.Fatalf("client alias lost: %+v", d.Clients)
	}
	if err := reloaded.DeleteServer(id); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Snapshot().Servers) != 0 {
		t.Fatal("delete did not persist")
	}
}

func TestWebUIStoreInvalidPort(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSettings(WebUIConfig{Port: 70000}, WebUIGeneral{}, WebUITransfer{}, WebUIEditor{}); err == nil {
		t.Fatal("invalid port was accepted")
	}
}

func TestWebUIStoreTerminalFontPreset(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSettings(WebUIConfig{TerminalFont: "jetbrains"}, WebUIGeneral{}, WebUITransfer{}, WebUIEditor{}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().WebUI.TerminalFont; got != "jetbrains" {
		t.Fatalf("terminal font lost: %q", got)
	}
	if err := s.UpdateSettings(WebUIConfig{TerminalFont: "fira"}, WebUIGeneral{}, WebUITransfer{}, WebUIEditor{}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().WebUI.TerminalFont; got != "fira" {
		t.Fatalf("fira preset lost: %q", got)
	}
	// Ids from older font lists fold into the current default.
	if err := s.UpdateSettings(WebUIConfig{TerminalFont: "cascadia"}, WebUIGeneral{}, WebUITransfer{}, WebUIEditor{}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().WebUI.TerminalFont; got != "jetbrains" {
		t.Fatalf("legacy preset not migrated: %q", got)
	}
	// Arbitrary CSS must never be persisted through the settings API.
	if err := s.UpdateSettings(WebUIConfig{TerminalFont: "mono'; color:red"}, WebUIGeneral{}, WebUITransfer{}, WebUIEditor{}); err == nil {
		t.Fatal("invalid terminal font preset was accepted")
	}
	if got := normalizeWebUIData(WebUIData{WebUI: WebUIConfig{TerminalFont: "menlo"}}).WebUI.TerminalFont; got != "jetbrains" {
		t.Fatalf("stored legacy preset not normalized: %q", got)
	}
}

func TestWebUIStoreConcurrent(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := string(rune('a' + i))
			if err := s.SetClientMeta("client"+id, WebUIClientMeta{Alias: id}); err != nil {
				t.Errorf("write: %v", err)
			}
			_ = s.Snapshot()
			_ = s.ServerDTOs()
			_ = s.EnabledServers()
		}(i)
	}
	wg.Wait()
	if len(s.Snapshot().Clients) != 16 {
		t.Fatalf("lost clients under concurrency: %d", len(s.Snapshot().Clients))
	}
}

func TestWebUIServerDTOsMaskPassword(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.AddServer(WebUIServer{Name: "a", Addr: "a:1", Password: "supersecret", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s.ServerDTOs())
	if string(b) == "" {
		t.Fatal("empty DTO")
	}
	var out []map[string]interface{}
	_ = json.Unmarshal(b, &out)
	raw := string(b)
	if contains(raw, "supersecret") {
		t.Fatal("DTO leaked plaintext password")
	}
	if out[0]["has_password"] != true {
		t.Fatalf("has_password missing: %s", raw)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestWebUIServerTransportOverride(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.AddServer(WebUIServer{Name: "a", Addr: "a.example.com:3000", Password: "pw", Transport: "udp", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	enabled := s.EnabledServers()
	if len(enabled) != 1 || enabled[0].Transport != "udp" {
		t.Fatalf("enabled servers = %+v, want transport udp", enabled)
	}
	if dto := s.ServerDTOs(); len(dto) != 1 || dto[0].Transport != "udp" {
		t.Fatalf("DTO transport = %+v", dto)
	}

	if err := s.UpdateServer(id, WebUIServer{Transport: "tcp", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if got := s.EnabledServers()[0].Transport; got != "tcp" {
		t.Fatalf("updated transport = %q, want tcp", got)
	}

	// Invalid values fall back to "inherit" instead of failing at dial time.
	if err := s.UpdateServer(id, WebUIServer{Transport: "quic", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if got := s.EnabledServers()[0].Transport; got != "" {
		t.Fatalf("invalid transport not normalised: %q", got)
	}
}

func TestWebUISetClientMetaClearsAlias(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetClientMeta("abc12345", WebUIClientMeta{Alias: "dev-box"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Clients["abc12345"].Alias; got != "dev-box" {
		t.Fatalf("alias = %q, want dev-box", got)
	}
	if err := s.SetClientMeta("abc12345", WebUIClientMeta{Alias: ""}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Clients["abc12345"].Alias; got != "" {
		t.Fatalf("alias not cleared: %q", got)
	}
}

func TestWebUIStoreProxyConfig(t *testing.T) {
	s, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := WebUIProxy{
		Socks: "127.0.0.1:1080",
		Maps: []ProxyMap{
			{Listen: "127.0.0.1:1022", Target: "127.0.0.1:22", Proto: "tcp"},
			{Listen: "127.0.0.1:5353", Target: "127.0.0.1:53", Proto: "udp"},
		},
		AutoStart: true,
	}
	if err := s.SetProxy("client1", cfg); err != nil {
		t.Fatal(err)
	}
	got := s.Proxy("client1")
	if got.Socks != cfg.Socks || len(got.Maps) != 2 || got.Maps[0] != cfg.Maps[0] || got.Maps[1] != cfg.Maps[1] || !got.AutoStart {
		t.Fatalf("proxy config lost: %+v", got)
	}
	if err := s.SetProxy("client1", WebUIProxy{Socks: "nonsense"}); err == nil {
		t.Fatal("invalid socks listen accepted")
	}
	if err := s.SetProxy("client1", WebUIProxy{
		Maps: []ProxyMap{{Listen: "127.0.0.1:1022", Target: "127.0.0.1:22"}, {Listen: "127.0.0.1:1022", Target: "127.0.0.1:23"}},
	}); err == nil {
		t.Fatal("duplicate forward listen accepted")
	}
	if err := s.SetProxy("client1", WebUIProxy{AutoStart: true}); err == nil {
		t.Fatal("auto-start without a listener accepted")
	}
}
