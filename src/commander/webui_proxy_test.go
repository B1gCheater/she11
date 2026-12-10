package commander

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebUIProxyConfigAPI(t *testing.T) {
	w := testWebUI(t)
	mux := http.NewServeMux()
	w.routes(mux)

	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/proxies/abc12345", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := put(`{"socks":"127.0.0.1:1080","maps":[{"listen":"127.0.0.1:1022","target":"127.0.0.1:22"}],"auto_start":false}`); code != http.StatusOK {
		t.Fatalf("save status = %d", code)
	}
	if got := w.store.Proxy("abc12345"); got.Socks != "127.0.0.1:1080" || len(got.Maps) != 1 {
		t.Fatalf("proxy not saved: %+v", got)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/proxies?client_id=abc12345", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"running":false`) {
		t.Fatalf("get = %d %s", rec.Code, rec.Body.String())
	}

	if code := put(`{"socks":"bad","maps":[]}`); code != http.StatusBadRequest {
		t.Fatalf("invalid config status = %d", code)
	}
	if code := put(`{"socks":"","maps":[],"auto_start":false}`); code != http.StatusOK {
		t.Fatalf("clear status = %d", code)
	}
	if _, ok := w.store.Proxies()["abc12345"]; ok {
		t.Fatal("empty proxy config was not removed")
	}
}
