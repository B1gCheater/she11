package commander

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// WebUIStore persists the WebUI-only configuration next to the executable.
// It deliberately never reads or writes she11_commander.toml.
type WebUIStore struct {
	mu   sync.RWMutex
	path string
	data WebUIData
}

// WebUIProxy is the persisted proxy configuration for one client. There is
// one proxy set per client: an optional SOCKS5 listener plus any number of
// TCP forwards.
type WebUIProxy struct {
	Socks     string     `json:"socks,omitempty"`
	Maps      []ProxyMap `json:"maps,omitempty"`
	AutoStart bool       `json:"auto_start,omitempty"`
}

// WebUIData is the on-disk schema (version 1).
type WebUIData struct {
	Version  int                        `json:"version"`
	WebUI    WebUIConfig                `json:"webui"`
	General  WebUIGeneral               `json:"general"`
	Transfer WebUITransfer              `json:"transfer"`
	Editor   WebUIEditor                `json:"editor"`
	Servers  []WebUIServer              `json:"servers"`
	Clients  map[string]WebUIClientMeta `json:"clients"`
	Proxies  map[string]WebUIProxy      `json:"proxies,omitempty"`
}

// WebUIEditor configures the staged text editor. Staging downloads a remote
// file once to the commander host; the browser then edits it page by page and
// only the changed pages are rebuilt and pushed back.
type WebUIEditor struct {
	PageBytes    int64 `json:"page_bytes"`
	MaxFileMB    int64 `json:"max_file_mb"`
	StageTTLMin  int   `json:"stage_ttl_min"`
	StageQuotaMB int64 `json:"stage_quota_mb"`
}

type WebUIConfig struct {
	Port                  int    `json:"port"`
	Theme                 string `json:"theme"`
	ShowOfflineRemembered bool   `json:"show_offline_remembered"`
	// TerminalFont is a preset id from the WebUI font list, never a raw CSS
	// font-family string. Both presets are embedded faces; "jetbrains" (or
	// empty) is the default.
	TerminalFont string `json:"terminal_font,omitempty"`
}

// terminalFontPresets mirrors the ids in webassets/app.js. Keeping the
// whitelist here prevents arbitrary CSS from being persisted through the API.
var terminalFontPresets = map[string]bool{
	"jetbrains": true, "fira": true,
}

// legacyTerminalFonts are ids accepted from older WebUI builds (or from a
// cached app.js). They are folded into the default preset so an upgrade does
// not fail the first save after the font list shrank.
var legacyTerminalFonts = map[string]bool{
	"bundled": true, "cascadia": true, "consolas": true,
	"menlo": true, "noto": true, "dejavu": true, "system": true,
}

// normalizeTerminalFont maps a stored or submitted id to a current preset.
// ok is false only for values that were never part of the font list, so the
// settings API still rejects arbitrary strings.
func normalizeTerminalFont(id string) (font string, ok bool) {
	if id == "" || id == "jetbrains" || legacyTerminalFonts[id] {
		return "jetbrains", true
	}
	if terminalFontPresets[id] {
		return id, true
	}
	return "", false
}

type WebUIGeneral struct {
	ShellType  string `json:"shell_type"`
	Transport  string `json:"transport"`
	IPProtocol string `json:"ip_protocol"`
	Timeout    int    `json:"timeout"`
}

type WebUITransfer struct {
	Compress    string `json:"compress"`
	ZstdLevel   string `json:"zstd_level"`
	Rate        int64  `json:"rate"`
	MaxSize     int64  `json:"max_size"`
	IdleTimeout int    `json:"idle_timeout"`
	Overwrite   bool   `json:"overwrite"`
}

type WebUIServer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Addr     string `json:"addr"`
	Password string `json:"password"`
	// Transport overrides the global default for this relay: "auto", "udp",
	// "tcp", or empty to inherit general.transport.
	Transport string `json:"transport,omitempty"`
	Enabled   bool   `json:"enabled"`
}

type WebUIClientMeta struct {
	Alias string `json:"alias"`
	// Note is legacy: the WebUI no longer shows or edits it, but the field is
	// kept so older she11_webui.json files round-trip without data loss.
	Note         string   `json:"note,omitempty"`
	Tags         []string `json:"tags"`
	LastHostname string   `json:"last_hostname"`
	LastOS       string   `json:"last_os"`
	LastArch     string   `json:"last_arch"`
	LastSeen     string   `json:"last_seen"`
}

// WebUIServerDTO never carries a plaintext password.
type WebUIServerDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Addr        string `json:"addr"`
	HasPassword bool   `json:"has_password"`
	Transport   string `json:"transport,omitempty"`
	Enabled     bool   `json:"enabled"`
}

func defaultWebUIData() WebUIData {
	d := WebUIData{
		Version: 1,
		WebUI: WebUIConfig{
			Port: 18080, Theme: "dark", ShowOfflineRemembered: true,
			TerminalFont: "jetbrains",
		},
		General: WebUIGeneral{
			ShellType: "default", Transport: "auto", IPProtocol: "auto", Timeout: 10,
		},
		Transfer: WebUITransfer{
			Compress: "zstd", ZstdLevel: "default", IdleTimeout: 300,
		},
		Editor: WebUIEditor{
			PageBytes: 256 << 10, MaxFileMB: 64, StageTTLMin: 180, StageQuotaMB: 512,
		},
		Servers: []WebUIServer{},
		Clients: map[string]WebUIClientMeta{},
		Proxies: map[string]WebUIProxy{},
	}
	return d
}

// NewWebUIStore loads <dir>/she11_webui.json, creating a default template if
// it does not exist. dir is normally os.Executable()'s directory.
func NewWebUIStore(dir string) (*WebUIStore, error) {
	if dir == "" {
		return nil, fmt.Errorf("webui store: empty directory")
	}
	s := &WebUIStore{path: filepath.Join(dir, "she11_webui.json")}
	if _, err := os.Stat(s.path); os.IsNotExist(err) {
		s.data = defaultWebUIData()
		if err := s.saveLocked(); err != nil {
			return nil, fmt.Errorf("create %s: %w", s.path, err)
		}
		return s, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.path, err)
	}
	d := defaultWebUIData()
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.path, err)
	}
	d = normalizeWebUIData(d)
	s.data = d
	return s, nil
}

func normalizeWebUIData(d WebUIData) WebUIData {
	def := defaultWebUIData()
	if d.Version == 0 {
		d.Version = 1
	}
	if d.WebUI.Port <= 0 || d.WebUI.Port > 65535 {
		d.WebUI.Port = def.WebUI.Port
	}
	if d.WebUI.Theme == "" {
		d.WebUI.Theme = def.WebUI.Theme
	}
	if font, ok := normalizeTerminalFont(d.WebUI.TerminalFont); ok {
		d.WebUI.TerminalFont = font
	} else {
		d.WebUI.TerminalFont = def.WebUI.TerminalFont
	}
	if d.General.ShellType == "" {
		d.General.ShellType = def.General.ShellType
	}
	if d.General.Transport == "" {
		d.General.Transport = def.General.Transport
	}
	if d.General.IPProtocol == "" {
		d.General.IPProtocol = def.General.IPProtocol
	}
	if d.General.Timeout <= 0 {
		d.General.Timeout = def.General.Timeout
	}
	if d.Transfer.Compress == "" {
		d.Transfer.Compress = def.Transfer.Compress
	}
	if d.Transfer.ZstdLevel == "" {
		d.Transfer.ZstdLevel = def.Transfer.ZstdLevel
	}
	if d.Transfer.IdleTimeout <= 0 {
		d.Transfer.IdleTimeout = def.Transfer.IdleTimeout
	}
	if d.Editor.PageBytes < 4096 || d.Editor.PageBytes > 4<<20 {
		d.Editor.PageBytes = def.Editor.PageBytes
	}
	if d.Editor.MaxFileMB <= 0 || d.Editor.MaxFileMB > 4096 {
		d.Editor.MaxFileMB = def.Editor.MaxFileMB
	}
	if d.Editor.StageTTLMin <= 0 || d.Editor.StageTTLMin > 1440 {
		d.Editor.StageTTLMin = def.Editor.StageTTLMin
	}
	if d.Editor.StageQuotaMB < 16 || d.Editor.StageQuotaMB > 65536 {
		d.Editor.StageQuotaMB = def.Editor.StageQuotaMB
	}
	if d.Servers == nil {
		d.Servers = []WebUIServer{}
	}
	if d.Clients == nil {
		d.Clients = map[string]WebUIClientMeta{}
	}
	if d.Proxies == nil {
		d.Proxies = map[string]WebUIProxy{}
	}
	for clientID, proxy := range d.Proxies {
		for i := range proxy.Maps {
			if proxy.Maps[i].Proto == "" {
				proxy.Maps[i].Proto = "tcp"
			}
		}
		d.Proxies[clientID] = proxy
	}
	for i := range d.Servers {
		if d.Servers[i].ID == "" {
			d.Servers[i].ID = fmt.Sprintf("srv-%d", i+1)
		}
		switch d.Servers[i].Transport {
		case "", "auto", "udp", "tcp":
		default:
			d.Servers[i].Transport = ""
		}
	}
	return d
}

// saveLocked writes a sibling temp file, syncs it, then renames over the
// destination. Caller must hold s.mu for writing.
func (s *WebUIStore) saveLocked() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Path returns the store file path.
func (s *WebUIStore) Path() string { return s.path }

// Snapshot returns a deep copy safe for concurrent readers.
func (s *WebUIStore) Snapshot() WebUIData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	raw, _ := json.Marshal(s.data)
	var out WebUIData
	_ = json.Unmarshal(raw, &out)
	return out
}

// Proxy returns the persisted proxy config for one client.
func (s *WebUIStore) Proxy(clientID string) WebUIProxy {
	d := s.Snapshot()
	return d.Proxies[clientID]
}

// Proxies returns all persisted proxy configs.
func (s *WebUIStore) Proxies() map[string]WebUIProxy {
	return s.Snapshot().Proxies
}

// SetProxy validates and persists one client's proxy config.
func (s *WebUIStore) SetProxy(clientID string, cfg WebUIProxy) error {
	if clientID == "" {
		return fmt.Errorf("client_id is required")
	}
	cfg.Socks = strings.TrimSpace(cfg.Socks)
	for i := range cfg.Maps {
		cfg.Maps[i].Listen = strings.TrimSpace(cfg.Maps[i].Listen)
		cfg.Maps[i].Target = strings.TrimSpace(cfg.Maps[i].Target)
		proto, err := normalizeProxyProto(cfg.Maps[i].Proto)
		if err != nil {
			return err
		}
		cfg.Maps[i].Proto = proto
	}
	if err := validateWebUIProxy(cfg); err != nil {
		return err
	}
	return s.mutate(func(d *WebUIData) error {
		if d.Proxies == nil {
			d.Proxies = map[string]WebUIProxy{}
		}
		if cfg.Socks == "" && len(cfg.Maps) == 0 && !cfg.AutoStart {
			delete(d.Proxies, clientID)
			return nil
		}
		d.Proxies[clientID] = cfg
		return nil
	})
}

func validateWebUIProxy(cfg WebUIProxy) error {
	if cfg.Socks != "" {
		if err := validateListenAddr(cfg.Socks); err != nil {
			return fmt.Errorf("socks5 listen: %w", err)
		}
	}
	seen := map[string]bool{}
	for _, m := range cfg.Maps {
		proto, err := normalizeProxyProto(m.Proto)
		if err != nil {
			return err
		}
		if err := validateListenAddr(m.Listen); err != nil {
			return fmt.Errorf("%s forward listen %q: %w", proto, m.Listen, err)
		}
		if err := validateTargetAddr(m.Target); err != nil {
			return fmt.Errorf("%s forward target %q: %w", proto, m.Target, err)
		}
		key := proto + "|" + m.Listen
		if seen[key] {
			return fmt.Errorf("duplicate %s forward listen address %s", proto, m.Listen)
		}
		seen[key] = true
	}
	if cfg.AutoStart && cfg.Socks == "" && len(cfg.Maps) == 0 {
		return fmt.Errorf("auto-start requires a listener")
	}
	return nil
}

// ServerDTOs returns the server list with passwords masked.
func (s *WebUIStore) ServerDTOs() []WebUIServerDTO {
	d := s.Snapshot()
	out := make([]WebUIServerDTO, 0, len(d.Servers))
	for _, srv := range d.Servers {
		out = append(out, WebUIServerDTO{
			ID: srv.ID, Name: srv.Name, Addr: srv.Addr,
			HasPassword: srv.Password != "", Transport: srv.Transport, Enabled: srv.Enabled,
		})
	}
	return out
}

// EnabledServers returns the configured relays as Commander server entries.
func (s *WebUIStore) EnabledServers() []ServerConf {
	d := s.Snapshot()
	out := make([]ServerConf, 0, len(d.Servers))
	for _, srv := range d.Servers {
		if !srv.Enabled {
			continue
		}
		out = append(out, ServerConf{Name: srv.Name, Addr: srv.Addr, Password: srv.Password, Transport: srv.Transport})
	}
	return out
}

// Config builds a Commander Config from the current WebUI data.
func (s *WebUIStore) Config() Config {
	d := s.Snapshot()
	var c Config
	c.Defaults()
	c.General.ShellType = d.General.ShellType
	c.General.Transport = d.General.Transport
	c.General.IPProtocol = d.General.IPProtocol
	c.General.Timeout = d.General.Timeout
	c.Servers = s.EnabledServers()
	c.Transfer.Compress = d.Transfer.Compress
	c.Transfer.ZstdLevel = d.Transfer.ZstdLevel
	c.Transfer.Rate = d.Transfer.Rate
	c.Transfer.MaxSize = d.Transfer.MaxSize
	c.Transfer.IdleTimeout = d.Transfer.IdleTimeout
	return c
}

func (s *WebUIStore) mutate(fn func(*WebUIData) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(&s.data); err != nil {
		return err
	}
	s.data = normalizeWebUIData(s.data)
	return s.saveLocked()
}

func nextServerID(d *WebUIData) string {
	for i := 1; ; i++ {
		id := fmt.Sprintf("srv-%d", i)
		used := false
		for _, s := range d.Servers {
			if s.ID == id {
				used = true
				break
			}
		}
		if !used {
			return id
		}
	}
}

// AddServer appends a relay. An empty password on add is allowed but useless.
func (s *WebUIStore) AddServer(srv WebUIServer) (string, error) {
	id := ""
	err := s.mutate(func(d *WebUIData) error {
		if srv.Name == "" || srv.Addr == "" {
			return fmt.Errorf("name and addr are required")
		}
		srv.ID = nextServerID(d)
		id = srv.ID
		d.Servers = append(d.Servers, srv)
		return nil
	})
	return id, err
}

func (s *WebUIStore) UpdateServer(id string, patch WebUIServer) error {
	return s.mutate(func(d *WebUIData) error {
		for i := range d.Servers {
			if d.Servers[i].ID != id {
				continue
			}
			if patch.Name != "" {
				d.Servers[i].Name = patch.Name
			}
			if patch.Addr != "" {
				d.Servers[i].Addr = patch.Addr
			}
			// Only overwrite the password when the user actively supplied one.
			if patch.Password != "" {
				d.Servers[i].Password = patch.Password
			}
			d.Servers[i].Transport = patch.Transport
			d.Servers[i].Enabled = patch.Enabled
			return nil
		}
		return fmt.Errorf("server %q not found", id)
	})
}

func (s *WebUIStore) DeleteServer(id string) error {
	return s.mutate(func(d *WebUIData) error {
		out := d.Servers[:0]
		found := false
		for _, srv := range d.Servers {
			if srv.ID == id {
				found = true
				continue
			}
			out = append(out, srv)
		}
		if !found {
			return fmt.Errorf("server %q not found", id)
		}
		d.Servers = out
		return nil
	})
}

// SetClientMeta merges online metadata into the remembered map.
func (s *WebUIStore) SetClientMeta(id string, meta WebUIClientMeta) error {
	return s.mutate(func(d *WebUIData) error {
		old := d.Clients[id]
		// Alias is a patch field: an empty value clears it. Nothing else in
		// the server touches Alias (TouchClients only updates last-seen data).
		old.Alias = meta.Alias
		if meta.Note != "" {
			old.Note = meta.Note
		}
		if meta.Tags != nil {
			old.Tags = meta.Tags
		}
		if meta.LastHostname != "" {
			old.LastHostname = meta.LastHostname
		}
		if meta.LastOS != "" {
			old.LastOS = meta.LastOS
		}
		if meta.LastArch != "" {
			old.LastArch = meta.LastArch
		}
		if meta.LastSeen != "" {
			old.LastSeen = meta.LastSeen
		}
		d.Clients[id] = old
		return nil
	})
}

// TouchClients updates last_seen for the given online client ids in one write.
func (s *WebUIStore) TouchClients(ids map[string]WebUIClientMeta) error {
	if len(ids) == 0 {
		return nil
	}
	return s.mutate(func(d *WebUIData) error {
		for id, m := range ids {
			old := d.Clients[id]
			if m.LastHostname != "" {
				old.LastHostname = m.LastHostname
			}
			if m.LastOS != "" {
				old.LastOS = m.LastOS
			}
			if m.LastArch != "" {
				old.LastArch = m.LastArch
			}
			old.LastSeen = time.Now().Format(time.RFC3339)
			d.Clients[id] = old
		}
		return nil
	})
}

func (s *WebUIStore) UpdateSettings(cfg WebUIConfig, general WebUIGeneral, transfer WebUITransfer, editor WebUIEditor) error {
	return s.mutate(func(d *WebUIData) error {
		if cfg.Port != 0 {
			if cfg.Port < 1 || cfg.Port > 65535 {
				return fmt.Errorf("webui.port must be 1..65535")
			}
			d.WebUI.Port = cfg.Port
		}
		if cfg.Theme != "" {
			d.WebUI.Theme = cfg.Theme
		}
		if cfg.TerminalFont != "" {
			font, ok := normalizeTerminalFont(cfg.TerminalFont)
			if !ok {
				return fmt.Errorf("webui.terminal_font: unknown preset %q", cfg.TerminalFont)
			}
			d.WebUI.TerminalFont = font
		}
		d.WebUI.ShowOfflineRemembered = cfg.ShowOfflineRemembered
		if general.ShellType != "" {
			d.General.ShellType = general.ShellType
		}
		if general.Transport != "" {
			d.General.Transport = general.Transport
		}
		if general.IPProtocol != "" {
			d.General.IPProtocol = general.IPProtocol
		}
		if general.Timeout != 0 {
			d.General.Timeout = general.Timeout
		}
		if transfer.Compress != "" {
			d.Transfer.Compress = transfer.Compress
		}
		if transfer.ZstdLevel != "" {
			d.Transfer.ZstdLevel = transfer.ZstdLevel
		}
		d.Transfer.Rate = transfer.Rate
		d.Transfer.MaxSize = transfer.MaxSize
		d.Transfer.IdleTimeout = transfer.IdleTimeout
		d.Transfer.Overwrite = transfer.Overwrite
		if editor.PageBytes != 0 {
			d.Editor.PageBytes = editor.PageBytes
		}
		if editor.MaxFileMB != 0 {
			d.Editor.MaxFileMB = editor.MaxFileMB
		}
		if editor.StageTTLMin != 0 {
			d.Editor.StageTTLMin = editor.StageTTLMin
		}
		if editor.StageQuotaMB != 0 {
			d.Editor.StageQuotaMB = editor.StageQuotaMB
		}
		return nil
	})
}
