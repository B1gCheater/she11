package commander

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"she11/src/shared/proto"
)

// WebUI is the local human-facing HTTP surface. It shares the process with CLI
// and MCP but owns its config (she11_webui.json) and its own PTY sessions.
type WebUI struct {
	cmd       *Commander
	store     *WebUIStore
	sessions  *webUISessions
	jobs      *webUIJobs
	stages    *webUIStages
	proxies   *webUIProxies
	server    *http.Server
	port      int
	noBrowser bool
	done      chan struct{}
}

// NewWebUI builds the local WebUI. base supplies TLS/resolver settings but is
// never mutated: each call builds a fresh Commander view from the store.
func NewWebUI(base *Commander, store *WebUIStore, portOverride int, noBrowser bool) *WebUI {
	port := store.Snapshot().WebUI.Port
	if portOverride > 0 {
		port = portOverride
	}
	w := &WebUI{
		cmd: base, store: store, sessions: newWebUISessions(),
		jobs: newWebUIJobs(), stages: newWebUIStages(),
		port: port, noBrowser: noBrowser, done: make(chan struct{}),
	}
	w.proxies = newWebUIProxies(w)
	return w
}

// StartWebUI is a convenience wrapper used by embedders.
func StartWebUI(base *Commander, store *WebUIStore, portOverride int, noBrowser bool) error {
	return NewWebUI(base, store, portOverride, noBrowser).Run()
}

// Run serves the embedded frontend on 127.0.0.1:<port> and blocks until the
// server stops.
func (w *WebUI) Run() error {
	if w.port < 1 || w.port > 65535 {
		return fmt.Errorf("webui port %d out of range", w.port)
	}
	mux := http.NewServeMux()
	w.routes(mux)
	w.server = &http.Server{
		Addr:              w.listenAddr(),
		Handler:           w.withGuards(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := net.Listen("tcp", w.server.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", w.server.Addr, err)
	}
	addr := fmt.Sprintf("http://127.0.0.1:%d", w.port)
	if !w.noBrowser {
		openBrowser(addr)
	}
	fmt.Fprintf(os.Stderr, "she11 WebUI listening on %s (Ctrl+C to stop)\n", addr)
	go w.stageJanitor()
	go w.proxies.AutoStart()
	err = w.server.Serve(ln)
	w.proxies.Close()
	w.sessions.CloseAll()
	w.stages.closeAll()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// listenAddr is the only address the WebUI ever binds: loopback, fixed.
func (w *WebUI) listenAddr() string { return fmt.Sprintf("127.0.0.1:%d", w.port) }

// Shutdown stops the HTTP server and all PTY sessions gracefully.
func (w *WebUI) Shutdown(ctx context.Context) error {
	if w.done != nil {
		select {
		case <-w.done:
		default:
			close(w.done)
		}
	}
	if w.server == nil {
		w.proxies.Close()
		w.sessions.CloseAll()
		return nil
	}
	err := w.server.Shutdown(ctx)
	w.proxies.Close()
	w.sessions.CloseAll()
	return err
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "webui: could not open browser: %v\n", err)
	}
}

// withGuards rejects cross-origin browser requests. Even though the WebUI has
// no login and binds loopback only, a malicious page could otherwise drive its
// API through the user's browser (DNS rebinding / CSRF).
func (w *WebUI) withGuards(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			u, err := url.Parse(origin)
			host := ""
			if err == nil {
				host = u.Hostname()
			}
			if host != "127.0.0.1" && host != "localhost" && host != "::1" {
				http.Error(rw, "origin not allowed", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(rw, r)
	})
}

func (w *WebUI) routes(mux *http.ServeMux) {
	// Static assets and SPA fallback.
	static, err := fs.Sub(webAssets, "webassets")
	if err == nil {
		fileServer := http.FileServer(http.FS(static))
		mux.HandleFunc("GET /vendor/", func(rw http.ResponseWriter, r *http.Request) {
			http.StripPrefix("/vendor/", http.FileServer(http.FS(mustSub(static, "vendor")))).ServeHTTP(rw, r)
		})
		mux.HandleFunc("GET /fonts/", func(rw http.ResponseWriter, r *http.Request) {
			http.StripPrefix("/fonts/", http.FileServer(http.FS(mustSub(static, "fonts")))).ServeHTTP(rw, r)
		})
		mux.HandleFunc("GET /app.css", func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Cache-Control", "no-store")
			fileServer.ServeHTTP(rw, r)
		})
		mux.HandleFunc("GET /app.js", func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Cache-Control", "no-store")
			fileServer.ServeHTTP(rw, r)
		})
	}
	mux.HandleFunc("GET /", w.handleIndex)
	mux.HandleFunc("GET /client/", w.handleIndex)
	mux.HandleFunc("GET /desktop-required", w.handleDesktopRequired)
	mux.HandleFunc("GET /favicon.ico", func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /api/state", w.handleState)
	mux.HandleFunc("GET /api/proxies", w.handleProxyGet)
	mux.HandleFunc("PUT /api/proxies/{client_id}", w.handleProxyPut)
	mux.HandleFunc("POST /api/proxies/{client_id}/start", w.handleProxyStart)
	mux.HandleFunc("POST /api/proxies/{client_id}/stop", w.handleProxyStop)
	mux.HandleFunc("POST /api/servers", w.handleAddServer)
	mux.HandleFunc("PUT /api/servers/", w.handleUpdateServer)
	mux.HandleFunc("DELETE /api/servers/", w.handleDeleteServer)
	mux.HandleFunc("POST /api/servers/probe", w.handleProbe)
	mux.HandleFunc("GET /api/clients", w.handleClients)
	mux.HandleFunc("PUT /api/clients/", w.handleClientMeta)
	mux.HandleFunc("PUT /api/settings", w.handleSettings)
	mux.HandleFunc("GET /api/ws/terminal", w.handleTerminal)
	mux.HandleFunc("GET /api/files/list", w.handleFileList)
	mux.HandleFunc("GET /api/files/stat", w.handleFileStat)
	mux.HandleFunc("GET /api/files/read", w.handleFileRead)
	mux.HandleFunc("GET /api/files/roots", w.handleFileRoots)
	mux.HandleFunc("POST /api/files/delete", w.handleFileDelete)
	mux.HandleFunc("POST /api/files/mkdir", w.handleFileOp(proto.ModeFileMkdir))
	mux.HandleFunc("POST /api/files/rename", w.handleFileOp(proto.ModeFileRename))
	mux.HandleFunc("POST /api/files/copy", w.handleFileOp(proto.ModeFileCopy))
	mux.HandleFunc("POST /api/files/move", w.handleFileOp(proto.ModeFileMove))
	mux.HandleFunc("GET /api/files/download", w.handleFileDownload)
	mux.HandleFunc("POST /api/files/upload", w.handleFileUpload)
	mux.HandleFunc("GET /api/files/progress", w.handleJob)
	mux.HandleFunc("POST /api/files/cancel", w.handleFileCancel)
	mux.HandleFunc("POST /api/files/stage", w.handleFileStage)
	mux.HandleFunc("GET /api/files/stage/page", w.handleStagePage)
	mux.HandleFunc("POST /api/files/stage/save", w.handleStageSave)
	mux.HandleFunc("POST /api/files/stage/reload", w.handleStageReload)
	mux.HandleFunc("DELETE /api/files/stage", w.handleStageDelete)
}

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		return f
	}
	return sub
}

func (w *WebUI) handleIndex(rw http.ResponseWriter, r *http.Request) {
	// Phones and tablets never get the SPA: no scripts, fonts or editor bundle
	// are sent. /?desktop=1 is the explicit escape hatch for false positives.
	if isMobileRequest(r) {
		writeDesktopOnly(rw)
		return
	}
	if r.URL.Query().Get("desktop") == "1" {
		http.SetCookie(rw, &http.Cookie{
			Name: "she11_desktop", Value: "1", Path: "/",
			MaxAge: 30 * 24 * 60 * 60, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
	}
	raw, err := webAssets.ReadFile("webassets/index.html")
	if err != nil {
		http.Error(rw, "embedded UI missing: "+err.Error(), http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	_, _ = rw.Write(raw)
}

func writeJSON(rw http.ResponseWriter, code int, v interface{}) {
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	rw.WriteHeader(code)
	_ = json.NewEncoder(rw).Encode(v)
}

func writeAPIError(rw http.ResponseWriter, code int, err error) {
	writeJSON(rw, code, map[string]interface{}{"ok": false, "error": err.Error()})
}

func decodeJSON(r *http.Request, dst interface{}) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(dst)
}

// commanderForCall builds a throwaway view with fresh store-derived config.
// It never mutates the shared base Commander, so concurrent HTTP calls do not
// race on cfg. TLS config and the DNS resolver are reused from the base.
func (w *WebUI) commanderForCall() *Commander {
	cfg := w.store.Config()
	cfg.Defaults()
	return &Commander{
		cfg:     cfg,
		tlsCfg:  w.cmd.tlsCfg,
		timeout: time.Duration(cfg.General.Timeout) * time.Second,
		resv:    w.cmd.resv,
	}
}

func (w *WebUI) transportKind() string {
	t := w.store.Snapshot().General.Transport
	if t == "udp" || t == "tcp" {
		return t
	}
	return "auto"
}

type webUIState struct {
	Version  int                        `json:"version"`
	WebUI    WebUIConfig                `json:"webui"`
	General  WebUIGeneral               `json:"general"`
	Transfer WebUITransfer              `json:"transfer"`
	Editor   WebUIEditor                `json:"editor"`
	Servers  []WebUIServerDTO           `json:"servers"`
	Clients  map[string]WebUIClientMeta `json:"clients"`
	Store    string                     `json:"store_path"`
}

func (w *WebUI) handleState(rw http.ResponseWriter, r *http.Request) {
	d := w.store.Snapshot()
	servers := make([]WebUIServerDTO, 0, len(d.Servers))
	for _, srv := range d.Servers {
		servers = append(servers, WebUIServerDTO{
			ID: srv.ID, Name: srv.Name, Addr: srv.Addr,
			HasPassword: srv.Password != "", Transport: srv.Transport, Enabled: srv.Enabled,
		})
	}
	writeJSON(rw, http.StatusOK, webUIState{
		Version: d.Version, WebUI: d.WebUI, General: d.General, Transfer: d.Transfer,
		Editor: d.Editor, Servers: servers, Clients: d.Clients, Store: w.store.Path(),
	})
}

func (w *WebUI) handleAddServer(rw http.ResponseWriter, r *http.Request) {
	var srv WebUIServer
	if err := decodeJSON(r, &srv); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(srv.Addr) == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("addr is required"))
		return
	}
	if !srv.Enabled && srv.Password == "" {
		// Still allow saving a disabled placeholder; no probe will use it.
	}
	id, err := w.store.AddServer(srv)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "id": id})
}

func serverIDFromPath(path, prefix string) string {
	return strings.Trim(strings.TrimPrefix(path, prefix), "/")
}

func (w *WebUI) handleUpdateServer(rw http.ResponseWriter, r *http.Request) {
	id := serverIDFromPath(r.URL.Path, "/api/servers/")
	var patch WebUIServer
	if err := decodeJSON(r, &patch); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	if err := w.store.UpdateServer(id, patch); err != nil {
		writeAPIError(rw, http.StatusNotFound, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true})
}

func (w *WebUI) handleDeleteServer(rw http.ResponseWriter, r *http.Request) {
	id := serverIDFromPath(r.URL.Path, "/api/servers/")
	if err := w.store.DeleteServer(id); err != nil {
		writeAPIError(rw, http.StatusNotFound, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true})
}

type webUIRelayRow struct {
	Name     string `json:"name"`
	Addr     string `json:"addr"`
	Status   string `json:"status"`
	Clients  int    `json:"clients"`
	Uptime   int64  `json:"uptime_sec"`
	Protocol string `json:"protocol"`
}

func (w *WebUI) handleProbe(rw http.ResponseWriter, r *http.Request) {
	servers := w.store.EnabledServers()
	// ?id= probes one specific server regardless of its enabled checkbox.
	// The bulk button keeps probing checked servers only.
	if id := strings.TrimSpace(r.URL.Query().Get("id")); id != "" {
		found := false
		for _, srv := range w.store.Snapshot().Servers {
			if srv.ID == id {
				servers = []ServerConf{{Name: srv.Name, Addr: srv.Addr, Password: srv.Password, Transport: srv.Transport}}
				found = true
				break
			}
		}
		if !found {
			writeAPIError(rw, http.StatusNotFound, fmt.Errorf("server %q not found", id))
			return
		}
	}
	c := w.commanderForCall()
	rows, reachable := c.probeServers(servers)
	effective := func(name, addr string) string {
		for _, srv := range servers {
			if srv.Name == name && srv.Addr == addr && srv.Transport != "" {
				return srv.Transport
			}
		}
		return w.transportKind()
	}
	out := make([]webUIRelayRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, webUIRelayRow{
			Name: row.name, Addr: row.addr, Status: row.status,
			Clients: row.clients, Uptime: row.uptime, Protocol: effective(row.name, row.addr),
		})
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok": true, "servers": out, "reachable": reachable, "total": len(rows),
	})
}

type webUIClient struct {
	ID             string   `json:"id"`
	Hostname       string   `json:"hostname,omitempty"`
	OS             string   `json:"os,omitempty"`
	Arch           string   `json:"arch,omitempty"`
	Username       string   `json:"username,omitempty"`
	Shells         []string `json:"shells,omitempty"`
	Caps           []string `json:"caps,omitempty"`
	ObservedAddr   string   `json:"observed_addr,omitempty"`
	Via            string   `json:"via,omitempty"`
	ActiveSessions int      `json:"active_sessions,omitempty"`
	MaxShell       int      `json:"max_shell,omitempty"`
	Online         bool     `json:"online"`
	Alias          string   `json:"alias,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	LastSeen       string   `json:"last_seen,omitempty"`
}

func (w *WebUI) handleClients(rw http.ResponseWriter, r *http.Request) {
	d := w.store.Snapshot()
	servers := w.store.EnabledServers()
	c := w.commanderForCall()
	clients, failures, err := c.queryClients(servers, w.transportKind())
	out := make([]webUIClient, 0, len(clients)+len(d.Clients))
	touched := map[string]WebUIClientMeta{}
	for _, cl := range clients {
		meta := d.Clients[cl.ID]
		touched[cl.ID] = WebUIClientMeta{
			LastHostname: cl.Hostname, LastOS: cl.OS, LastArch: cl.Arch,
		}
		out = append(out, webUIClient{
			ID: cl.ID, Hostname: cl.Hostname, OS: cl.OS, Arch: cl.Arch,
			Username: cl.Username, Shells: cl.Shells, Caps: cl.Caps,
			ObservedAddr: cl.ObservedAddr, Via: cl.Via,
			ActiveSessions: cl.ActiveSessions, MaxShell: cl.MaxShell,
			Online: true, Alias: meta.Alias, Tags: meta.Tags,
			LastSeen: time.Now().Format(time.RFC3339),
		})
	}
	if d.WebUI.ShowOfflineRemembered {
		online := map[string]bool{}
		for _, cl := range clients {
			online[cl.ID] = true
		}
		ids := make([]string, 0, len(d.Clients))
		for id := range d.Clients {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if online[id] {
				continue
			}
			meta := d.Clients[id]
			// Only devices the user actually annotated belong in the offline
			// memory view; otherwise every device ever seen would clutter it.
			if meta.Alias == "" && len(meta.Tags) == 0 {
				continue
			}
			out = append(out, webUIClient{
				ID: id, Hostname: meta.LastHostname, OS: meta.LastOS, Arch: meta.LastArch,
				Online: false, Alias: meta.Alias, Tags: meta.Tags,
				LastSeen: meta.LastSeen,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].ID < out[j].ID
	})
	_ = w.store.TouchClients(touched)
	result := map[string]interface{}{
		"ok": true, "clients": out, "total": len(out), "server_errors": failures,
	}
	if err != nil {
		result["error"] = err.Error()
	}
	writeJSON(rw, http.StatusOK, result)
}

func (w *WebUI) handleClientMeta(rw http.ResponseWriter, r *http.Request) {
	id := serverIDFromPath(strings.TrimSuffix(r.URL.Path, "/meta"), "/api/clients/")
	if id == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client id is required"))
		return
	}
	var meta WebUIClientMeta
	if err := decodeJSON(r, &meta); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	if err := w.store.SetClientMeta(id, meta); err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true})
}

func (w *WebUI) handleSettings(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		WebUI    WebUIConfig   `json:"webui"`
		General  WebUIGeneral  `json:"general"`
		Transfer WebUITransfer `json:"transfer"`
		Editor   WebUIEditor   `json:"editor"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	// Never persist a non-loopback listen address: the field does not exist.
	if err := w.store.UpdateSettings(req.WebUI, req.General, req.Transfer, req.Editor); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	restart := req.WebUI.Port != 0 && req.WebUI.Port != w.port
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok": true, "restart_required": restart,
		"message": map[bool]string{
			true:  "port saved; restart --webui for it to take effect",
			false: "settings saved",
		}[restart],
	})
}

// query helpers shared with the file handlers.
func (w *WebUI) fileCtx(r *http.Request) (context.Context, *Commander, []ServerConf, string) {
	return r.Context(), w.commanderForCall(), w.store.EnabledServers(), w.transportKind()
}
