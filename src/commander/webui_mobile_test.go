package commander

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsMobileUA(t *testing.T) {
	cases := []struct {
		ua   string
		want bool
	}{
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15", true},
		{"Mozilla/5.0 (Linux; Android 14; Pixel 7) AppleWebKit/537.36 Mobile Safari/537.36", true},
		{"Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15", true},
		{"Mozilla/5.0 (Windows Phone 10.0; Android 6.0.1) Microsoft Edge/15.0", true},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36", false},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15", false},
		{"curl/8.5.0", false},
	}
	for _, tc := range cases {
		if got := isMobileUA(tc.ua); got != tc.want {
			t.Errorf("isMobileUA(%q) = %v, want %v", tc.ua, got, tc.want)
		}
	}
}

func serveIndex(t *testing.T, w *WebUI, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	w.routes(mux)
	rec := httptest.NewRecorder()
	w.withGuards(mux).ServeHTTP(rec, req)
	return rec
}

func TestWebUIIndexBlocksMobileBrowsers(t *testing.T) {
	w := testWebUI(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Mobile/15E148")
	rec := serveIndex(t, w, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "requires a desktop browser") {
		t.Fatalf("mobile browser did not get the desktop-only notice: %s", body)
	}
	if strings.Contains(body, "/app.js") || strings.Contains(body, "xterm") {
		t.Fatal("mobile browser must not receive the SPA assets")
	}
}

func TestWebUIIndexServesDesktopBrowsers(t *testing.T) {
	w := testWebUI(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0 Safari/537.36")
	rec := serveIndex(t, w, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "/app.js") {
		t.Fatal("desktop browser did not receive the SPA")
	}
}

func TestWebUIMobileEscapeHatchSetsCookie(t *testing.T) {
	w := testWebUI(t)
	req := httptest.NewRequest(http.MethodGet, "/?desktop=1", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14; Pixel 7) Mobile Safari/537.36")
	rec := serveIndex(t, w, req)
	if !strings.Contains(rec.Body.String(), "/app.js") {
		t.Fatal("desktop=1 must bypass the mobile block")
	}
	found := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == "she11_desktop" && c.Value == "1" {
			found = true
		}
	}
	if !found {
		t.Fatal("desktop=1 must set the she11_desktop cookie")
	}

	// A later request with the cookie keeps working even without the query.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14; Pixel 7) Mobile Safari/537.36")
	req2.AddCookie(&http.Cookie{Name: "she11_desktop", Value: "1"})
	if rec2 := serveIndex(t, w, req2); !strings.Contains(rec2.Body.String(), "/app.js") {
		t.Fatal("she11_desktop cookie did not bypass the mobile block")
	}
}

func TestWebUISecCHUAMobileBlocks(t *testing.T) {
	w := testWebUI(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0 Safari/537.36")
	req.Header.Set("Sec-CH-UA-Mobile", "?1")
	if rec := serveIndex(t, w, req); !strings.Contains(rec.Body.String(), "requires a desktop browser") {
		t.Fatal("Sec-CH-UA-Mobile must be honoured")
	}
}

func TestWebUIDesktopRequiredRoute(t *testing.T) {
	w := testWebUI(t)
	req := httptest.NewRequest(http.MethodGet, "/desktop-required", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0 Safari/537.36")
	rec := serveIndex(t, w, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "requires a desktop browser") {
		t.Fatalf("desktop-required route: %d %s", rec.Code, rec.Body.String())
	}
}
