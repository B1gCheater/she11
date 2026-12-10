// Package proto defines the control-plane messages exchanged over the
// control stream. Frames are JSON (low-frequency control plane; the data
// plane stays raw bytes per session stream).
package proto

import "encoding/json"

// Control message types.
const (
	THello         = "hello"
	THelloAck      = "hello_ack"
	TAuth          = "auth"
	TAuthResult    = "auth_result"
	THeartbeat     = "heartbeat"
	THeartbeatAck  = "heartbeat_ack"
	TListClients   = "list_clients"
	TClientList    = "client_list"
	TServerInfoReq = "server_info_req"
	TServerInfo    = "server_info"
	TOpen          = "open"
	TOpenResult    = "open_result"
	TOpenSession   = "open_session"
	TSessionAccept = "session_accept"
	TSessionReject = "session_reject"
	TResize        = "resize"
	TExit          = "exit"
	TClose         = "close"
	TGoingAway     = "going_away"
	TFileResult    = "file_result"
)

// Error codes (human-readable Reason must always accompany non-zero codes).
const (
	CodeOK               = 0
	CodeClientOffline    = 1
	CodeClientDenied     = 2
	CodeAuthzDenied      = 3
	CodeShellUnavailable = 4
	CodeSessionLimit     = 5
	CodeServerBusy       = 6
	CodeTimeout          = 7
	CodeProtoMismatch    = 8
	CodeNotEnrolled      = 9
	CodeBadMagic         = 10
	CodeBadPassword      = 11
	CodeNoShell          = 12
	CodeExecCwd          = 13
	CodeExecEnv          = 14
	CodeFileNotFound     = 15
	CodeFilePermission   = 16
	CodeFileExists       = 17
	CodeFileTooLarge     = 18
	CodeFileIO           = 19
	CodeFileChecksum     = 20
	CodeFileIsDir        = 21
	CodeFileIsLink       = 22
	CodeConnectFailed    = 23 // proxy target could not be dialed
)

// Session modes. "pty" is an interactive terminal, "exec" is the legacy
// one-shot path that still uses a PTY, and "exec_pipe" is the non-PTY
// one-shot path with tagged stdout/stderr frames. A client must reject any
// mode it does not know instead of treating it as interactive.
const (
	ModePTY        = "pty"
	ModeExec       = "exec"
	ModeExecPipe   = "exec_pipe"
	ModeFileGet    = "file_get"    // commander pulls a file/dir from the client
	ModeFilePut    = "file_put"    // commander pushes a file/dir to the client
	ModeFileStat   = "file_stat"   // structured Lstat, result as JSON on the data stream
	ModeFileList   = "file_list"   // paginated directory listing, JSON on the data stream
	ModeFileRead   = "file_read"   // bounded text/base64 read, JSON on the data stream
	ModeFileRoots  = "file_roots"  // filesystem roots (drives), JSON on the data stream
	ModeFileDelete = "file_delete" // remove a file or directory tree, JSON result on the data stream
	ModeFileMkdir  = "file_mkdir"  // create a directory tree
	ModeFileRename = "file_rename" // rename a path on the client
	ModeFileCopy   = "file_copy"   // copy a file/tree locally on the client
	ModeFileMove   = "file_move"   // move a file/tree locally on the client

	// Proxy sessions. ModeTCP connects one target and carries a raw byte
	// stream. ModeUDP carries a SOCKS5 UDP association as length-prefixed
	// datagrams over the stream.
	ModeTCP = "tcp"
	ModeUDP = "udp_associate"
)

// Compression modes for file transfer. "none" still uses a tar container for
// directories: archiving is what gives a byte stream file boundaries, while
// compression only makes it smaller.
const (
	CompressNone = "none"
	CompressZstd = "zstd"
	CompressGzip = "gzip"
)

// File kinds carried in an Open/OpenResult for file transfer.
const (
	KindFile  = "file"
	KindDir   = "dir"
	KindDrive = "drive"
)

// Capability and feature strings. These are additive: an absent string means
// "not supported", so an old peer simply falls back to the legacy path.
const (
	// Client capabilities, advertised in Hello.Caps.
	CapExecPipe        = "exec_pipe"
	CapExecCwdEnv      = "exec_cwd_env"
	CapExecSplitStderr = "exec_split_stderr"

	// File-transfer capabilities. Additive like the others: an absent string
	// means "not supported", so a commander can reject before submitting
	// anything instead of streaming bytes an old client would misread.
	CapFile        = "file"
	CapFileDir     = "file_dir"
	CapFileZstd    = "file_zstd"
	CapFileGzip    = "file_gzip"
	CapFileInspect = "file_inspect" // structured stat/list/read (file_list, file_stat, file_read)
	CapFileDelete  = "file_delete"  // file_delete (files and directory trees)
	CapFileOps     = "file_ops"     // file_mkdir / file_rename / file_copy / file_move
	CapFileRoots   = "file_roots"   // file_roots (drive/root listing)

	// Proxy capabilities.
	CapTCP = "tcp_proxy"     // mode=tcp with Open.Target
	CapUDP = "udp_associate" // mode=udp_associate framed SOCKS5 UDP

	// Relay features, advertised in HelloAck.Features. A commander must not
	// send fields a relay cannot forward: an old relay decodes Open into a
	// fixed struct and silently drops unknown JSON fields.
	FeatureRelayCaps  = "relay_caps"
	FeatureOpenCwdEnv = "relay_open_cwd_env"
	FeatureFile       = "file_transfer"
	FeatureProxy      = "proxy" // forwards Open.Target and honours proxy half-close
)

// Envelope wraps every control frame.
type Envelope struct {
	Type string          `json:"type"`
	Seq  uint64          `json:"seq"`
	Msg  json.RawMessage `json:"msg,omitempty"`
}

// NewEnvelope builds an envelope with a marshalled payload.
func NewEnvelope(t string, seq uint64, msg interface{}) (*Envelope, error) {
	var raw json.RawMessage
	if msg != nil {
		b, err := json.Marshal(msg)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	return &Envelope{Type: t, Seq: seq, Msg: raw}, nil
}

// Decode unmarshals the envelope payload into T.
func Decode[T any](e *Envelope) (T, error) {
	var v T
	err := json.Unmarshal(e.Msg, &v)
	return v, err
}

// Hello is sent by both roles right after opening the control stream.
type Hello struct {
	Role        string   `json:"role"` // "client" | "commander"
	Magic       string   `json:"magic,omitempty"`
	ClientID    string   `json:"client_id,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Hostname    string   `json:"hostname,omitempty"`
	OS          string   `json:"os,omitempty"`
	Arch        string   `json:"arch,omitempty"`
	Username    string   `json:"username,omitempty"`
	Shells      []string `json:"shells,omitempty"`
	MaxShell    int      `json:"max_shell,omitempty"`
	Caps        []string `json:"caps,omitempty"`
}

// HelloAck is sent by the server once the peer identity is validated.
type HelloAck struct {
	ServerName string   `json:"server_name"`
	Features   []string `json:"features,omitempty"`
}

// Auth carries the commander password (inside TLS).
type Auth struct {
	Password string `json:"password"`
	// Console identifies the operator console process. One WebUI/CLI/MCP
	// process keeps a single id across all of its connections, so a relay can
	// count "how many operators are connected" instead of "how many sockets".
	// Empty means an older commander that predates this field.
	Console string `json:"console,omitempty"`
}

// AuthResult answers an Auth.
type AuthResult struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// Heartbeat proves the peer process is alive and healthy.
type Heartbeat struct {
	ActiveSessions int `json:"active_sessions"`
}

// HeartbeatAck answers a heartbeat.
type HeartbeatAck struct{}

// ListClients requests the online client roster.
type ListClients struct{}

// ClientInfo is one row of the roster.
type ClientInfo struct {
	ID             string   `json:"id"`
	Hostname       string   `json:"hostname,omitempty"`
	OS             string   `json:"os,omitempty"`
	Arch           string   `json:"arch,omitempty"`
	Username       string   `json:"username,omitempty"`
	Shells         []string `json:"shells,omitempty"`
	ObservedAddr   string   `json:"observed_addr,omitempty"`
	Via            string   `json:"via,omitempty"`
	ConnectedAt    int64    `json:"connected_at,omitempty"`
	LastSeen       int64    `json:"last_seen,omitempty"`
	ActiveSessions int      `json:"active_sessions,omitempty"`
	MaxShell       int      `json:"max_shell,omitempty"`
	Caps           []string `json:"caps,omitempty"`
}

// ClientList is the server's answer.
type ClientList struct {
	Clients    []ClientInfo `json:"clients"`
	ServerName string       `json:"server_name,omitempty"`
}

// ServerInfoReq requests server status.
type ServerInfoReq struct{}

// ServerInfo answers it.
type ServerInfo struct {
	Name         string `json:"name"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Version      string `json:"version,omitempty"`
	UptimeSec    int64  `json:"uptime_sec"`
	ClientCount  int    `json:"client_count"`
	SessionCount int    `json:"session_count"`
	ObservedAddr string `json:"observed_addr,omitempty"`
	PublicAddr   string `json:"public_addr,omitempty"`
}

// Open asks the server to open a session to a client (commander -> server).
type Open struct {
	ClientID  string   `json:"client_id"`
	Shell     string   `json:"shell"` // cmd|powershell|pwsh|bash|fish|zsh|sh|default
	Mode      string   `json:"mode"`  // pty | exec | exec_pipe | file_get | file_put
	Term      string   `json:"term,omitempty"`
	ColorTerm string   `json:"colorterm,omitempty"`
	Cols      int      `json:"cols"`
	Rows      int      `json:"rows"`
	Command   string   `json:"command,omitempty"`
	Operator  string   `json:"operator,omitempty"`
	Cwd       string   `json:"cwd,omitempty"`
	Env       []string `json:"env,omitempty"`

	// File transfer (ModeFileGet / ModeFilePut).
	Path      string `json:"path,omitempty"`      // remote path being read or written
	Kind      string `json:"kind,omitempty"`      // file | dir (source kind, for file_put)
	Size      int64  `json:"size,omitempty"`      // source size in bytes, 0 = unknown
	Files     int    `json:"files,omitempty"`     // source file count, 0 = unknown
	Compress  string `json:"compress,omitempty"`  // none | zstd | gzip
	Overwrite bool   `json:"overwrite,omitempty"` // merge/overwrite existing destination
	Preserve  bool   `json:"preserve,omitempty"`  // keep mode + mtime
	Symlinks  string `json:"symlinks,omitempty"`  // skip | keep
	MaxSize   int64  `json:"max_size,omitempty"`  // receiver-side cap, 0 = unlimited

	// Client-local file operations (rename/copy/move) and inspection.
	Dest     string `json:"dest,omitempty"`      // destination path on the client
	Offset   int    `json:"offset,omitempty"`    // file_list: first entry index
	Limit    int    `json:"limit,omitempty"`     // file_list: max entries in one page
	MaxBytes int64  `json:"max_bytes,omitempty"` // file_read: cap on returned bytes

	// Proxy sessions. Target is host:port; a domain is resolved by the client
	// with its own DNS so the commander never leaks the lookup.
	Target string `json:"target,omitempty"`
}

// OpenResult reports the session setup outcome.
type OpenResult struct {
	OK        bool   `json:"ok"`
	Code      int    `json:"code"`
	Reason    string `json:"reason,omitempty"`
	SessionID string `json:"session_id,omitempty"`

	// File transfer metadata, filled from SessionAccept. Kind is empty for
	// non-file modes; Size/Files are 0 when the sender cannot report them
	// without an extra walk (a remote directory download).
	Kind  string `json:"kind,omitempty"`
	Size  int64  `json:"size,omitempty"`
	Files int    `json:"files,omitempty"`
}

// OpenSession is the reverse-flow request (server -> client control stream).
type OpenSession struct {
	SessionID string   `json:"session_id"`
	Shell     string   `json:"shell"`
	Mode      string   `json:"mode"`
	Term      string   `json:"term,omitempty"`
	ColorTerm string   `json:"colorterm,omitempty"`
	Cols      int      `json:"cols"`
	Rows      int      `json:"rows"`
	Command   string   `json:"command,omitempty"`
	Operator  string   `json:"operator,omitempty"`
	Cwd       string   `json:"cwd,omitempty"`
	Env       []string `json:"env,omitempty"`

	// File transfer, mirrored from Open.
	Path      string `json:"path,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Files     int    `json:"files,omitempty"`
	Compress  string `json:"compress,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Preserve  bool   `json:"preserve,omitempty"`
	Symlinks  string `json:"symlinks,omitempty"`
	MaxSize   int64  `json:"max_size,omitempty"`
	Dest      string `json:"dest,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	MaxBytes  int64  `json:"max_bytes,omitempty"`

	// Proxy, mirrored from Open.
	Target string `json:"target,omitempty"`
}

// SessionAccept confirms a spawned shell (client -> server). For file modes it
// also carries the resolved source metadata, which the relay copies into
// OpenResult so the commander can size its progress display.
type SessionAccept struct {
	SessionID string `json:"session_id"`
	Kind      string `json:"kind,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Files     int    `json:"files,omitempty"`
}

// SessionReject refuses a spawn.
type SessionReject struct {
	SessionID string `json:"session_id"`
	Code      int    `json:"code"`
	Reason    string `json:"reason"`
}

// Resize updates the PTY size.
type Resize struct {
	SessionID string `json:"session_id"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
}

// FileResult is the receiver's acknowledgement for a file-mode session. It is
// sent on the control stream after the destination is committed (or on
// failure), so the sender knows the bytes actually landed before it closes the
// connection.
type FileResult struct {
	SessionID     string `json:"session_id"`
	OK            bool   `json:"ok"`
	Bytes         int64  `json:"bytes,omitempty"`
	SHA256        string `json:"sha256,omitempty"`         // wire payload hash (legacy)
	ContentSHA256 string `json:"content_sha256,omitempty"` // uncompressed content hash
	Code          int    `json:"code,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// ExitMsg reports the session end.
type ExitMsg struct {
	SessionID string `json:"session_id"`
	Code      int    `json:"code"`
	Signal    int    `json:"signal,omitempty"`
}

// CloseMsg asks to terminate a session.
type CloseMsg struct {
	SessionID string `json:"session_id"`
}

// GoingAway announces graceful shutdown.
type GoingAway struct {
	Reason string `json:"reason,omitempty"`
}
