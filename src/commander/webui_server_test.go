package commander

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testWebUI(t *testing.T) *WebUI {
	t.Helper()
	store, err := NewWebUIStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddServer(WebUIServer{Name: "relay", Addr: "relay.example.com:2079", Password: "supersecret", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	base := &Commander{}
	return NewWebUI(base, store, 0, true)
}

func TestWebUIListenAddrAlwaysLoopback(t *testing.T) {
	w := testWebUI(t)
	if got := w.listenAddr(); got != "127.0.0.1:18080" {
		t.Fatalf("unexpected listen address %q", got)
	}
	w2 := NewWebUI(&Commander{}, w.store, 19999, true)
	if got := w2.listenAddr(); got != "127.0.0.1:19999" {
		t.Fatalf("override changed ip? %q", got)
	}
	if w.store.Snapshot().WebUI.Port != 18080 {
		t.Fatal("--webui-port must not be persisted")
	}
}

func TestWebUIStateMasksPassword(t *testing.T) {
	w := testWebUI(t)
	mux := http.NewServeMux()
	w.routes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	rec := httptest.NewRecorder()
	w.withGuards(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "supersecret") {
		t.Fatalf("state leaked plaintext password: %s", body)
	}
	if !strings.Contains(body, `"has_password":true`) {
		t.Fatalf("state missing has_password: %s", body)
	}
}

func TestWebUIGuardRejectsForeignOrigin(t *testing.T) {
	w := testWebUI(t)
	mux := http.NewServeMux()
	w.routes(mux)
	handler := w.withGuards(mux)
	for _, origin := range []string{"https://evil.example", "http://attacker.test", "null"} {
		req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("origin %q: status %d, want 403", origin, rec.Code)
		}
	}
	for _, origin := range []string{"http://127.0.0.1:18080", "http://localhost:18080"} {
		req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("origin %q: status %d, want 200", origin, rec.Code)
		}
	}
}

func TestWebUISettingsRejectBadPort(t *testing.T) {
	w := testWebUI(t)
	mux := http.NewServeMux()
	w.routes(mux)
	body := `{"webui":{"port":70000,"theme":"dark","show_offline_remembered":true}}`
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad port status %d: %s", rec.Code, rec.Body.String())
	}
	if w.store.Snapshot().WebUI.Port != 18080 {
		t.Fatal("invalid port persisted")
	}
}

func TestWebUISettingsSaveAndRestartFlag(t *testing.T) {
	w := testWebUI(t)
	mux := http.NewServeMux()
	w.routes(mux)
	body := `{"webui":{"port":19090,"theme":"dark","show_offline_remembered":true},"general":{"shell_type":"default","transport":"auto","ip_protocol":"auto","timeout":12},"transfer":{"compress":"zstd","zstd_level":"better"}}`
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["restart_required"] != true {
		t.Fatalf("restart flag missing: %s", rec.Body.String())
	}
	if w.store.Snapshot().General.Timeout != 12 {
		t.Fatal("settings not saved")
	}
}

func TestWebUIStaticAssetsEmbedded(t *testing.T) {
	for _, name := range []string{
		"webassets/index.html", "webassets/app.js", "webassets/app.css",
		"webassets/vendor/xterm.js", "webassets/vendor/xterm.css",
		"webassets/vendor/addon-fit.js",
	} {
		if _, err := webAssets.ReadFile(name); err != nil {
			t.Errorf("embedded asset missing %s: %v", name, err)
		}
	}
}

func TestProbeUnknownServerID(t *testing.T) {
	w := testWebUI(t)
	mux := http.NewServeMux()
	w.routes(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/servers/probe?id=does-not-exist", nil)
	rec := httptest.NewRecorder()
	w.withGuards(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not found") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}
