package filetransfer

import (
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// sanitizeArchiveName turns a tar entry name into a safe relative path. A tar
// entry is attacker-controlled data: without this, "../../.ssh/authorized_keys"
// or "C:\Windows\..." would write outside the destination directory.
func sanitizeArchiveName(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("file transfer: empty or NUL archive entry")
	}
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("file transfer: absolute archive entry %q", name)
	}
	if len(name) >= 2 && name[1] == ':' {
		return "", fmt.Errorf("file transfer: drive-qualified archive entry %q", name)
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("file transfer: escaping archive entry %q", name)
	}
	for _, part := range strings.Split(clean, "/") {
		if err := checkComponent(part); err != nil {
			return "", err
		}
	}
	return filepath.FromSlash(clean), nil
}

func checkComponent(part string) error {
	if part == "" || part == "." || part == ".." {
		return fmt.Errorf("file transfer: invalid path component %q", part)
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	if strings.ContainsAny(part, ":<>\"|?*") {
		return fmt.Errorf("file transfer: Windows-invalid character in %q", part)
	}
	if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
		return fmt.Errorf("file transfer: Windows-invalid trailing dot/space in %q", part)
	}
	base := part
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return fmt.Errorf("file transfer: Windows reserved name %q", part)
	}
	if len(base) == 4 {
		up := strings.ToUpper(base)
		if (strings.HasPrefix(up, "COM") || strings.HasPrefix(up, "LPT")) && up[3] >= '1' && up[3] <= '9' {
			return fmt.Errorf("file transfer: Windows reserved name %q", part)
		}
	}
	return nil
}
