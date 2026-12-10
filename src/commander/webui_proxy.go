package commander

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"
)

// webUIProxies owns the proxy runners started from the WebUI. They live in
// the WebUI process: stopping the WebUI stops them, which is why the UI also
// persists a per-client auto-start flag.
type webUIProxies struct {
	w       *WebUI
	mu      sync.Mutex
	runners map[string]*ProxyRunner
	closed  bool
}

func newWebUIProxies(w *WebUI) *webUIProxies {
	return &webUIProxies{w: w, runners: map[string]*ProxyRunner{}}
}

// Start (re)starts the proxy for one client using the persisted config.
func (p *webUIProxies) Start(clientID string) (ProxyStatus, error) {
	cfg := p.w.store.Proxy(clientID)
	if cfg.Socks == "" && len(cfg.Maps) == 0 {
		return ProxyStatus{ClientID: clientID}, fmt.Errorf("no proxy configured for %s", clientID)
	}
	if err := validateWebUIProxy(cfg); err != nil {
		return ProxyStatus{ClientID: clientID, Socks: cfg.Socks, Maps: cfg.Maps}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ProxyStatus{ClientID: clientID}, fmt.Errorf("webui is shutting down")
	}
	if old := p.runners[clientID]; old != nil {
		old.Stop()
		delete(p.runners, clientID)
	}
	c := p.w.commanderForCall()
	opts := ProxyOptions{
		Listen:    cfg.Socks,
		Maps:      cfg.Maps,
		MaxConns:  128,
		ProtoKind: p.w.transportKind(),
	}
	r, err := c.StartProxy(context.Background(), p.w.store.EnabledServers(), clientID, opts)
	if err != nil {
		return ProxyStatus{ClientID: clientID, Socks: cfg.Socks, Maps: cfg.Maps}, err
	}
	p.runners[clientID] = r
	return r.Status(), nil
}

// Stop stops one client's proxy and forgets its runner. The config remains.
func (p *webUIProxies) Stop(clientID string) ProxyStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.runners[clientID]; r != nil {
		r.Stop()
		delete(p.runners, clientID)
	}
	cfg := p.w.store.Proxy(clientID)
	return ProxyStatus{ClientID: clientID, Socks: cfg.Socks, Maps: cfg.Maps}
}

// Status reports the live runner or the persisted (stopped) config.
func (p *webUIProxies) Status(clientID string) ProxyStatus {
	p.mu.Lock()
	r := p.runners[clientID]
	p.mu.Unlock()
	if r != nil {
		st := r.Status()
		if st.Running {
			return st
		}
	}
	cfg := p.w.store.Proxy(clientID)
	return ProxyStatus{ClientID: clientID, Socks: cfg.Socks, Maps: cfg.Maps}
}

func (p *webUIProxies) Running(clientID string) bool {
	return p.Status(clientID).Running
}

// AutoStart restores proxies marked auto_start. A client that is offline
// simply fails to resolve and is skipped; it is not retried until the next
// start or WebUI boot.
func (p *webUIProxies) AutoStart() {
	for clientID, cfg := range p.w.store.Proxies() {
		if !cfg.AutoStart || (cfg.Socks == "" && len(cfg.Maps) == 0) {
			continue
		}
		clientID := clientID
		go func() {
			if _, err := p.Start(clientID); err != nil {
				log.Printf("webui: auto-start proxy for %s: %v", clientID, err)
			}
		}()
	}
}

func (p *webUIProxies) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	runners := p.runners
	p.runners = map[string]*ProxyRunner{}
	p.mu.Unlock()
	for _, r := range runners {
		r.Stop()
	}
}

func (w *WebUI) handleProxyGet(rw http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	if clientID == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id is required"))
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok":     true,
		"config": w.store.Proxy(clientID),
		"status": w.proxies.Status(clientID),
	})
}

func (w *WebUI) handleProxyPut(rw http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client_id")
	var req struct {
		Socks     string     `json:"socks"`
		Maps      []ProxyMap `json:"maps"`
		AutoStart bool       `json:"auto_start"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	cfg := WebUIProxy{Socks: req.Socks, Maps: req.Maps, AutoStart: req.AutoStart}
	if err := w.store.SetProxy(clientID, cfg); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	wasRunning := w.proxies.Running(clientID)
	if !wasRunning {
		writeJSON(rw, http.StatusOK, map[string]interface{}{
			"ok": true, "config": w.store.Proxy(clientID), "status": w.proxies.Status(clientID),
		})
		return
	}
	if cfg.Socks == "" && len(cfg.Maps) == 0 {
		// Saving an empty configuration while running means "stop".
		writeJSON(rw, http.StatusOK, map[string]interface{}{
			"ok": true, "config": w.store.Proxy(clientID), "status": w.proxies.Stop(clientID),
		})
		return
	}
	st, err := w.proxies.Start(clientID)
	if err != nil {
		st = w.proxies.Status(clientID)
		st.Error = err.Error()
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok": true, "config": w.store.Proxy(clientID), "status": st,
	})
}

func (w *WebUI) handleProxyStart(rw http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client_id")
	st, err := w.proxies.Start(clientID)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "status": st})
}

func (w *WebUI) handleProxyStop(rw http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client_id")
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok": true, "status": w.proxies.Stop(clientID),
	})
}
