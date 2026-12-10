package commander

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"
)

// webUIProxies owns the proxy runners started from the WebUI. SOCKS5 and the
// port forwards have independent runtimes so each has its own Start/Stop.
type webUIProxies struct {
	w        *WebUI
	opMu     sync.Mutex // serializes start/stop network work; never held by Status
	mu       sync.Mutex // guards the maps and closed
	socks    map[string]*ProxyRunner
	forwards map[string]*ProxyRunner
	closed   bool
}

func newWebUIProxies(w *WebUI) *webUIProxies {
	return &webUIProxies{
		w:        w,
		socks:    map[string]*ProxyRunner{},
		forwards: map[string]*ProxyRunner{},
	}
}

func stoppedProxyStatus(clientID, kind string, cfg WebUIProxy) ProxyStatus {
	if kind == "socks" {
		return ProxyStatus{ClientID: clientID, Socks: cfg.Socks}
	}
	return ProxyStatus{ClientID: clientID, Maps: cfg.Maps}
}

// Start (re)starts one listener kind for a client: "socks" or "forward".
func (p *webUIProxies) Start(clientID, kind string) (ProxyStatus, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	cfg := p.w.store.Proxy(clientID)
	opts := ProxyOptions{MaxConns: 128, ProtoKind: p.w.transportKind()}
	switch kind {
	case "socks":
		if cfg.Socks == "" {
			return stoppedProxyStatus(clientID, kind, cfg), fmt.Errorf("SOCKS5 listen address is required")
		}
		opts.Listen = cfg.Socks
	case "forward":
		if len(cfg.Maps) == 0 {
			return stoppedProxyStatus(clientID, kind, cfg), fmt.Errorf("add at least one forward")
		}
		opts.Maps = cfg.Maps
	default:
		return stoppedProxyStatus(clientID, kind, cfg), fmt.Errorf("unknown proxy kind %q", kind)
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return stoppedProxyStatus(clientID, kind, cfg), fmt.Errorf("webui is shutting down")
	}
	var old *ProxyRunner
	if kind == "socks" {
		old = p.socks[clientID]
		delete(p.socks, clientID)
	} else {
		old = p.forwards[clientID]
		delete(p.forwards, clientID)
	}
	p.mu.Unlock()
	if old != nil {
		old.Stop()
	}
	c := p.w.commanderForCall()
	r, err := c.StartProxy(context.Background(), p.w.store.EnabledServers(), clientID, opts)
	if err != nil {
		return stoppedProxyStatus(clientID, kind, cfg), err
	}
	p.mu.Lock()
	if kind == "socks" {
		p.socks[clientID] = r
	} else {
		p.forwards[clientID] = r
	}
	p.mu.Unlock()
	return r.Status(), nil
}

// Stop stops one listener kind. The persisted config remains.
func (p *webUIProxies) Stop(clientID, kind string) (ProxyStatus, error) {
	if kind != "socks" && kind != "forward" {
		return stoppedProxyStatus(clientID, kind, p.w.store.Proxy(clientID)), fmt.Errorf("unknown proxy kind %q", kind)
	}
	p.opMu.Lock()
	p.mu.Lock()
	var r *ProxyRunner
	if kind == "socks" {
		r = p.socks[clientID]
		delete(p.socks, clientID)
	} else {
		r = p.forwards[clientID]
		delete(p.forwards, clientID)
	}
	p.mu.Unlock()
	if r != nil {
		r.Stop()
	}
	p.opMu.Unlock()
	return stoppedProxyStatus(clientID, kind, p.w.store.Proxy(clientID)), nil
}

// Status returns the live SOCKS and forward status, falling back to the
// persisted config when a listener is stopped.
func (p *webUIProxies) Status(clientID string) (ProxyStatus, ProxyStatus) {
	p.mu.Lock()
	sr := p.socks[clientID]
	fr := p.forwards[clientID]
	p.mu.Unlock()
	cfg := p.w.store.Proxy(clientID)
	socks := stoppedProxyStatus(clientID, "socks", cfg)
	forwards := stoppedProxyStatus(clientID, "forward", cfg)
	if sr != nil {
		if st := sr.Status(); st.Running {
			socks = st
		}
	}
	if fr != nil {
		if st := fr.Status(); st.Running {
			forwards = st
		}
	}
	return socks, forwards
}

func (p *webUIProxies) kindRunning(clientID, kind string) bool {
	p.mu.Lock()
	var r *ProxyRunner
	if kind == "socks" {
		r = p.socks[clientID]
	} else {
		r = p.forwards[clientID]
	}
	p.mu.Unlock()
	return r != nil && r.Status().Running
}

// AutoStart restores proxies marked auto_start. A client that is offline
// simply fails to resolve and is skipped.
func (p *webUIProxies) AutoStart() {
	for clientID, cfg := range p.w.store.Proxies() {
		if !cfg.AutoStart {
			continue
		}
		clientID := clientID
		if cfg.Socks != "" {
			go func() {
				if _, err := p.Start(clientID, "socks"); err != nil {
					log.Printf("webui: auto-start socks5 for %s: %v", clientID, err)
				}
			}()
		}
		if len(cfg.Maps) > 0 {
			go func() {
				if _, err := p.Start(clientID, "forward"); err != nil {
					log.Printf("webui: auto-start forwards for %s: %v", clientID, err)
				}
			}()
		}
	}
}

func (p *webUIProxies) Close() {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	socks := p.socks
	forwards := p.forwards
	p.socks = map[string]*ProxyRunner{}
	p.forwards = map[string]*ProxyRunner{}
	p.mu.Unlock()
	for _, r := range socks {
		r.Stop()
	}
	for _, r := range forwards {
		r.Stop()
	}
}

func proxyKindFromRequest(r *http.Request) (string, error) {
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "socks"
	}
	if kind != "socks" && kind != "forward" {
		return "", fmt.Errorf("kind must be socks or forward")
	}
	return kind, nil
}

func (w *WebUI) handleProxyGet(rw http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	if clientID == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id is required"))
		return
	}
	socks, forwards := w.proxies.Status(clientID)
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok":       true,
		"config":   w.store.Proxy(clientID),
		"socks":    socks,
		"forwards": forwards,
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
	old := w.store.Proxy(clientID)
	socksWas := w.proxies.kindRunning(clientID, "socks")
	forwardsWas := w.proxies.kindRunning(clientID, "forward")
	if err := w.store.SetProxy(clientID, cfg); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	socksChanged := old.Socks != w.store.Proxy(clientID).Socks
	forwardsChanged := !sameProxyMaps(old.Maps, w.store.Proxy(clientID).Maps)

	var socksErr, forwardsErr error
	if socksChanged && socksWas {
		if cfg.Socks == "" {
			_, _ = w.proxies.Stop(clientID, "socks")
		} else {
			_, socksErr = w.proxies.Start(clientID, "socks")
		}
	}
	if forwardsChanged && forwardsWas {
		if len(cfg.Maps) == 0 {
			_, _ = w.proxies.Stop(clientID, "forward")
		} else {
			_, forwardsErr = w.proxies.Start(clientID, "forward")
		}
	}
	socks, forwards := w.proxies.Status(clientID)
	if socksErr != nil {
		socks = stoppedProxyStatus(clientID, "socks", w.store.Proxy(clientID))
		socks.Error = socksErr.Error()
	}
	if forwardsErr != nil {
		forwards = stoppedProxyStatus(clientID, "forward", w.store.Proxy(clientID))
		forwards.Error = forwardsErr.Error()
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{
		"ok": true, "config": w.store.Proxy(clientID), "socks": socks, "forwards": forwards,
	})
}

func sameProxyMaps(a, b []ProxyMap) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (w *WebUI) handleProxyStart(rw http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client_id")
	kind, err := proxyKindFromRequest(r)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	// The Start buttons send only their own field, so an unfinished row in
	// the other listener kind cannot block this one.
	var req struct {
		Socks *string     `json:"socks"`
		Maps  *[]ProxyMap `json:"maps"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeAPIError(rw, http.StatusBadRequest, err)
			return
		}
	}
	if req.Socks != nil || req.Maps != nil {
		cfg := w.store.Proxy(clientID)
		if req.Socks != nil {
			cfg.Socks = *req.Socks
		}
		if req.Maps != nil {
			cfg.Maps = *req.Maps
		}
		if err := w.store.SetProxy(clientID, cfg); err != nil {
			writeAPIError(rw, http.StatusBadRequest, err)
			return
		}
	}
	st, err := w.proxies.Start(clientID, kind)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "kind": kind, "status": st})
}

func (w *WebUI) handleProxyStop(rw http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client_id")
	kind, err := proxyKindFromRequest(r)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	st, err := w.proxies.Stop(clientID, kind)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "kind": kind, "status": st})
}
