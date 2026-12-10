package client

import (
	"errors"
	"os"
	"time"

	"she11/src/shared/filetransfer"
	"she11/src/shared/frame"
	"she11/src/shared/logx"
	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

// idleFileStream aborts a transfer that stops making progress. The relay
// normally closes the stream when the sender disappears, but this is a
// backstop against a half-open transport.
type idleFileStream struct {
	transport.Stream
	timeout time.Duration
}

func (s idleFileStream) Read(p []byte) (int, error) {
	if s.timeout > 0 {
		if d, ok := s.Stream.(interface{ SetReadDeadline(time.Time) error }); ok {
			_ = d.SetReadDeadline(time.Now().Add(s.timeout))
		}
	}
	return s.Stream.Read(p)
}

func (s idleFileStream) Write(p []byte) (int, error) {
	if s.timeout > 0 {
		if d, ok := s.Stream.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = d.SetWriteDeadline(time.Now().Add(s.timeout))
		}
	}
	return s.Stream.Write(p)
}

const fileIdleTimeout = 5 * time.Minute

func isFileMode(mode string) bool {
	return mode == proto.ModeFileGet || mode == proto.ModeFilePut || mode == proto.ModeFileDelete ||
		mode == proto.ModeFileMkdir || mode == proto.ModeFileRename || mode == proto.ModeFileCopy ||
		mode == proto.ModeFileMove || mode == proto.ModeTCP || mode == proto.ModeUDP ||
		isInspectMode(mode)
}

// fileErrorCode maps a local file error onto the protocol's stable vocabulary.
func fileErrorCode(err error) (int, string) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return proto.CodeFileNotFound, err.Error()
	case errors.Is(err, os.ErrPermission):
		return proto.CodeFilePermission, err.Error()
	case errors.Is(err, filetransfer.ErrExists):
		return proto.CodeFileExists, err.Error()
	case errors.Is(err, filetransfer.ErrTooLarge):
		return proto.CodeFileTooLarge, err.Error()
	case errors.Is(err, filetransfer.ErrChecksum), errors.Is(err, filetransfer.ErrBadTrailer):
		return proto.CodeFileChecksum, err.Error()
	default:
		return proto.CodeFileIO, err.Error()
	}
}

// ackHashMatches accepts either the new content hash or the legacy wire hash,
// so a new receiver and an old sender (or vice versa) still agree.
func ackHashMatches(ack proto.FileResult, stats filetransfer.Stats) bool {
	if ack.ContentSHA256 != "" {
		return ack.ContentSHA256 == stats.SHA256
	}
	if ack.SHA256 != "" {
		return ack.SHA256 == stats.WireSHA256 || ack.SHA256 == stats.SHA256
	}
	return true
}

func fileOptions(o proto.OpenSession) filetransfer.Options {
	compress := o.Compress
	if compress == "" {
		compress = proto.CompressNone
	}
	symlinks := o.Symlinks
	if symlinks == "" {
		symlinks = "skip"
	}
	return filetransfer.Options{
		Compress:  compress,
		Overwrite: o.Overwrite,
		Preserve:  o.Preserve,
		Symlinks:  symlinks,
		MaxSize:   o.MaxSize,
	}
}

func validCompress(c string) bool {
	switch c {
	case "", proto.CompressNone, proto.CompressZstd, proto.CompressGzip:
		return true
	}
	return false
}

// runFileGet streams a local file or directory to the commander.
func (c *Client) runFileGet(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	reject := func(code int, reason string) {
		_ = ctl.Send(proto.TSessionReject, proto.SessionReject{
			SessionID: o.SessionID, Code: code, Reason: reason})
		_ = stm.Close()
	}
	if o.Path == "" {
		reject(proto.CodeProtoMismatch, "file_get requires a path")
		return
	}
	if !validCompress(o.Compress) {
		reject(proto.CodeProtoMismatch, "unsupported compression "+o.Compress)
		return
	}
	kind, total, files, err := filetransfer.InspectShallow(o.Path)
	if err != nil {
		code, reason := fileErrorCode(err)
		reject(code, reason)
		return
	}
	opts := fileOptions(o)
	if o.MaxSize > 0 && total > o.MaxSize {
		reject(proto.CodeFileTooLarge, "source exceeds max_size")
		return
	}
	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{
		SessionID: o.SessionID, Kind: kind, Size: total, Files: files}); err != nil {
		_ = stm.Close()
		return
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-state.ctx.Done():
			if d, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = d.SetReadDeadline(time.Now())
			}
			if d, ok := stm.(interface{ SetWriteDeadline(time.Time) error }); ok {
				_ = d.SetWriteDeadline(time.Now())
			}
			_ = stm.Close()
		case <-done:
		}
	}()

	stats, err := filetransfer.SendPath(idleFileStream{stm, fileIdleTimeout}, o.Path, opts, total, files, nil)
	_ = stm.Close()
	if err != nil {
		logx.Printf("file_get %s failed: %v", o.Path, err)
		return
	}
	// The receiver acknowledges after it has committed the file. Waiting for
	// it keeps the connection open long enough for the trailer to flush, and
	// makes a receiver-side failure visible instead of a false success.
	select {
	case ack := <-state.fileAck:
		if !ack.OK {
			logx.Printf("file_get %s rejected by receiver: %s", o.Path, ack.Reason)
			return
		}
		if !ackHashMatches(ack, stats) {
			logx.Printf("file_get %s: receiver hash mismatch (content=%s wire=%s)", o.Path, ack.ContentSHA256, ack.SHA256)
			return
		}
	case <-time.After(5 * time.Minute):
		logx.Printf("file_get %s: no acknowledgement from receiver", o.Path)
		return
	}
	logx.Printf("file_get %s sent kind=%s bytes=%d files=%d wire=%d sha=%s",
		o.Path, stats.Kind, stats.Bytes, stats.Files, stats.WireBytes, stats.SHA256)
}

// runFilePut receives a file or directory from the commander.
func (c *Client) runFilePut(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	reject := func(code int, reason string) {
		_ = ctl.Send(proto.TSessionReject, proto.SessionReject{
			SessionID: o.SessionID, Code: code, Reason: reason})
		_ = stm.Close()
	}
	if o.Path == "" {
		reject(proto.CodeProtoMismatch, "file_put requires a path")
		return
	}
	kind := o.Kind
	if kind != proto.KindFile && kind != proto.KindDir {
		reject(proto.CodeProtoMismatch, "file_put requires kind=file|dir")
		return
	}
	if !validCompress(o.Compress) {
		reject(proto.CodeProtoMismatch, "unsupported compression "+o.Compress)
		return
	}
	if info, err := os.Lstat(o.Path); err == nil {
		if !o.Overwrite {
			reject(proto.CodeFileExists, "destination exists: "+o.Path)
			return
		}
		if kind == proto.KindDir && !info.IsDir() {
			reject(proto.CodeFileIO, "destination is not a directory: "+o.Path)
			return
		}
		if kind == proto.KindFile && info.IsDir() {
			reject(proto.CodeFileIO, "destination is a directory: "+o.Path)
			return
		}
	} else if !os.IsNotExist(err) {
		code, reason := fileErrorCode(err)
		reject(code, reason)
		return
	}
	opts := fileOptions(o)
	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{
		SessionID: o.SessionID, Kind: kind, Size: o.Size, Files: o.Files}); err != nil {
		_ = stm.Close()
		return
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-state.ctx.Done():
			if d, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = d.SetReadDeadline(time.Now())
			}
			if d, ok := stm.(interface{ SetWriteDeadline(time.Time) error }); ok {
				_ = d.SetWriteDeadline(time.Now())
			}
			_ = stm.Close()
		case <-done:
		}
	}()

	stats, err := filetransfer.ReceivePath(idleFileStream{stm, fileIdleTimeout}, o.Path, kind, opts, o.Size, nil)
	ack := proto.FileResult{SessionID: o.SessionID, OK: err == nil, Bytes: stats.Bytes,
		SHA256: stats.WireSHA256, ContentSHA256: stats.SHA256}
	if err != nil {
		ack.Code, ack.Reason = fileErrorCode(err)
	}
	_ = ctl.Send(proto.TFileResult, ack)
	_ = stm.Close()
	if err != nil {
		logx.Printf("file_put %s failed: %v", o.Path, err)
		return
	}
	logx.Printf("file_put %s received kind=%s bytes=%d files=%d wire=%d sha=%s",
		o.Path, stats.Kind, stats.Bytes, stats.Files, stats.WireBytes, stats.SHA256)
}
