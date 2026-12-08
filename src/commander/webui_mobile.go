package commander

import (
	"net/http"
	"strings"
)

// The WebUI is intentionally desktop-only: terminals, the multi-column file
// manager and the code editor do not fit a phone. Mobile browsers get a small
// static notice instead of the SPA, so no scripts, fonts or editor bundle are
// ever downloaded on a phone.
//
// A false positive (a desktop browser with a mobile-looking UA, or a touch
// laptop) can be escaped once with /?desktop=1, which sets a cookie and a
// localStorage flag; afterwards the full UI loads normally.

const desktopOnlyHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>she11 - desktop browser required</title>
<style>
  :root { color-scheme: dark; }
  * { box-sizing: border-box; }
  body {
    margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
    padding: 28px 20px;
    background: radial-gradient(900px 500px at 50% -10%, #16203a 0%, #0b0d12 60%);
    color: #d7def0;
    font: 15px/1.7 -apple-system, "Segoe UI", Roboto, sans-serif;
  }
  .card {
    width: 100%; max-width: 460px; padding: 30px 26px;
    background: #12151d; border: 1px solid #232936; border-radius: 16px;
    box-shadow: 0 24px 60px rgba(0,0,0,.45);
  }
  .logo {
    display: inline-flex; align-items: center; justify-content: center;
    width: 44px; height: 44px; border-radius: 12px; margin-bottom: 18px;
    background: rgba(56,189,248,.12); border: 1px solid rgba(56,189,248,.36);
    color: #38bdf8; font: 700 18px/1 ui-monospace, Consolas, monospace;
  }
  h1 { margin: 0 0 12px; font-size: 18px; letter-spacing: .2px; }
  p { margin: 0 0 12px; color: #9aa7bd; font-size: 13.5px; }
  code {
    display: inline-block; margin-top: 2px; padding: 7px 10px; border-radius: 8px;
    background: #0b0d12; border: 1px solid #232936; color: #9fd0ee;
    font: 12px/1.5 ui-monospace, Consolas, monospace; word-break: break-all;
  }
  .foot { margin-top: 20px; padding-top: 14px; border-top: 1px solid #232936; }
  a { color: #5b6470; font-size: 12px; text-decoration: none; }
  a:hover { color: #38bdf8; text-decoration: underline; }
</style>
</head>
<body>
  <main class="card">
    <div class="logo">&gt;_</div>
    <h1>she11 WebUI requires a desktop browser</h1>
    <p>This console is built for terminals, a multi-column file manager and a code editor. A phone screen cannot fit it, so the interface is not rendered here.</p>
    <p>Open it from a computer over an SSH tunnel, for example:</p>
    <code>ssh -N -L 127.0.0.1:1337:127.0.0.1:1337 root@your-host</code>
    <div class="foot">
      <a href="/?desktop=1">Wrong detection? Open anyway (layout will break)</a>
    </div>
  </main>
</body>
</html>
`

var mobileUAMarkers = []string{
	"android", "iphone", "ipod", "ipad", "windows phone", "iemobile",
	"opera mini", "blackberry", "bb10", "webos", "kindle", "silk/", "playbook",
}

// isMobileUA is deliberately conservative: it only matches markers that mean
// "phone/tablet browser", never generic "mobile" tokens that can appear in
// desktop compatibility strings.
func isMobileUA(ua string) bool {
	ua = strings.ToLower(ua)
	for _, marker := range mobileUAMarkers {
		if strings.Contains(ua, marker) {
			return true
		}
	}
	return false
}

func desktopForced(r *http.Request) bool {
	if r.URL.Query().Get("desktop") == "1" {
		return true
	}
	c, err := r.Cookie("she11_desktop")
	return err == nil && c.Value == "1"
}

func isMobileRequest(r *http.Request) bool {
	if desktopForced(r) {
		return false
	}
	if strings.EqualFold(r.Header.Get("Sec-CH-UA-Mobile"), "?1") {
		return true
	}
	return isMobileUA(r.UserAgent())
}

func writeDesktopOnly(rw http.ResponseWriter) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	_, _ = rw.Write([]byte(desktopOnlyHTML))
}

func (w *WebUI) handleDesktopRequired(rw http.ResponseWriter, r *http.Request) {
	writeDesktopOnly(rw)
}
