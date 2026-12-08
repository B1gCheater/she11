package commander

import (
	"fmt"
	"net/url"
	"strings"
)

// remoteBaseName returns the final element of a path reported by a client.
// The commander may run on Linux while the client is Windows, so both
// separators must be understood; filepath.Base on Linux would otherwise keep
// the entire "D:\dir\file.txt" string as the base name.
func remoteBaseName(p string) string {
	p = strings.TrimRight(p, "/\\")
	if p == "" {
		return ""
	}
	if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
		p = p[i+1:]
	}
	if len(p) == 2 && p[1] == ':' {
		return p[:1]
	}
	return p
}

// attachmentDisposition builds a Content-Disposition value that survives
// non-ASCII names (common on Chinese Windows). It always provides an ASCII
// fallback and adds the RFC 5987 UTF-8 form for capable browsers.
func attachmentDisposition(name string) string {
	var ascii strings.Builder
	needsUTF8 := false
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			ascii.WriteByte('_')
			continue
		}
		if r > 0x7e {
			ascii.WriteByte('_')
			needsUTF8 = true
			continue
		}
		ascii.WriteRune(r)
	}
	disp := fmt.Sprintf("attachment; filename=%q", ascii.String())
	if needsUTF8 {
		disp += "; filename*=UTF-8''" + url.PathEscape(name)
	}
	return disp
}
