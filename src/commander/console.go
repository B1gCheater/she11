package commander

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"time"
)

// consoleID identifies this commander process (the "operator console"). A
// relay counts distinct console ids instead of raw sockets, so one WebUI with
// many PTY terminals still counts as a single commander. CLI and MCP each run
// as their own console process.
//
// The id is generated once per process and reused by every connection this
// process makes, including the short-lived Commander views built per WebUI
// request.
var consoleID = newConsoleID()

func newConsoleID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
}

// ConsoleID exposes the process console id for logs and tests.
func ConsoleID() string { return consoleID }
