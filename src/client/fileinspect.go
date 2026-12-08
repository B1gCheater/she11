package client

import (
	"encoding/json"
	"errors"

	"she11/src/shared/fileinspect"
	"she11/src/shared/frame"
	"she11/src/shared/logx"
	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

// isInspectMode reports whether a session is a read-only structured
// inspection. Like file transfers, these never occupy a max-shell slot.
func isInspectMode(mode string) bool {
	return mode == proto.ModeFileStat || mode == proto.ModeFileList || mode == proto.ModeFileRead ||
		mode == proto.ModeFileRoots
}

// runFileDelete handles a destructive file operation. The client never
// confirms: the operator already chose the path (CLI/MCP/WebUI all make their
// own policy decision). os.RemoveAll covers files, symlinks and trees.
func (c *Client) runFileDelete(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	reject := func(code int, reason string) {
		_ = ctl.Send(proto.TSessionReject, proto.SessionReject{
			SessionID: o.SessionID, Code: code, Reason: reason})
		_ = stm.Close()
	}
	if o.Path == "" {
		reject(proto.CodeProtoMismatch, "file_delete requires a path")
		return
	}
	res, err := fileinspect.Delete(o.Path)
	if err != nil {
		code, reason := inspectErrorCode(err)
		reject(code, reason)
		return
	}
	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{
		SessionID: o.SessionID, Kind: res.Kind}); err != nil {
		_ = stm.Close()
		return
	}
	data, err := json.Marshal(res)
	if err != nil {
		logx.Printf("file_delete %s: marshal failed: %v", o.Path, err)
		_ = stm.Close()
		return
	}
	_, _ = stm.Write(data)
	_ = stm.Close()
}

// runFileOps handles client-local mkdir/rename/copy/move. Dest is required for
// rename/copy/move; Overwrite is the explicit opt-in to replace an existing
// destination. The result travels as JSON on the data stream.
func (c *Client) runFileOps(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	reject := func(code int, reason string) {
		_ = ctl.Send(proto.TSessionReject, proto.SessionReject{
			SessionID: o.SessionID, Code: code, Reason: reason})
		_ = stm.Close()
	}
	if o.Path == "" {
		reject(proto.CodeProtoMismatch, o.Mode+" requires a path")
		return
	}
	if o.Mode != proto.ModeFileMkdir && o.Dest == "" {
		reject(proto.CodeProtoMismatch, o.Mode+" requires a destination")
		return
	}

	var res *fileinspect.OpResult
	var err error
	switch o.Mode {
	case proto.ModeFileMkdir:
		res, err = fileinspect.Mkdir(o.Path)
	case proto.ModeFileRename:
		res, err = fileinspect.Rename(o.Path, o.Dest, o.Overwrite)
	case proto.ModeFileCopy:
		res, err = fileinspect.Copy(o.Path, o.Dest, o.Overwrite)
	case proto.ModeFileMove:
		res, err = fileinspect.Move(o.Path, o.Dest, o.Overwrite)
	default:
		reject(proto.CodeProtoMismatch, "unknown file operation "+o.Mode)
		return
	}
	if err != nil {
		code, reason := inspectErrorCode(err)
		reject(code, reason)
		return
	}
	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{SessionID: o.SessionID, Kind: res.Kind}); err != nil {
		_ = stm.Close()
		return
	}
	data, err := json.Marshal(res)
	if err != nil {
		logx.Printf("file op %s: marshal failed: %v", o.Mode, err)
		_ = stm.Close()
		return
	}
	_, _ = stm.Write(data)
	_ = stm.Close()
}

func inspectErrorCode(err error) (int, string) {
	switch {
	case errors.Is(err, fileinspect.ErrIsDir):
		return proto.CodeFileIsDir, err.Error()
	case errors.Is(err, fileinspect.ErrIsLink):
		return proto.CodeFileIsLink, err.Error()
	case errors.Is(err, fileinspect.ErrExists):
		return proto.CodeFileExists, err.Error()
	case errors.Is(err, fileinspect.ErrUnsafe):
		return proto.CodeProtoMismatch, err.Error()
	}
	return fileErrorCode(err)
}

// runFileInspect answers a stat/list/read request. The result travels as a
// single JSON document on the session's data stream; the relay only copies
// bytes, so no new control message type or pending-channel handling is needed.
func (c *Client) runFileInspect(o proto.OpenSession, stm transport.Stream, ctl *frame.Control, state *clientSession) {
	reject := func(code int, reason string) {
		_ = ctl.Send(proto.TSessionReject, proto.SessionReject{
			SessionID: o.SessionID, Code: code, Reason: reason})
		_ = stm.Close()
	}
	if o.Path == "" && o.Mode != proto.ModeFileRoots {
		reject(proto.CodeProtoMismatch, "inspection mode requires a path")
		return
	}

	var payload interface{}
	var kind string
	var size int64
	switch o.Mode {
	case proto.ModeFileStat:
		res, err := fileinspect.Stat(o.Path)
		if err != nil {
			code, reason := inspectErrorCode(err)
			reject(code, reason)
			return
		}
		kind, size, payload = res.Entry.Kind, res.Entry.Size, res
	case proto.ModeFileList:
		res, err := fileinspect.List(o.Path, o.Offset, o.Limit)
		if err != nil {
			code, reason := inspectErrorCode(err)
			reject(code, reason)
			return
		}
		kind, payload = proto.KindDir, res
	case proto.ModeFileRead:
		res, err := fileinspect.Read(o.Path, o.MaxBytes)
		if err != nil {
			code, reason := inspectErrorCode(err)
			reject(code, reason)
			return
		}
		kind, size, payload = res.Kind, res.Bytes, res
	case proto.ModeFileRoots:
		res, err := fileinspect.Roots()
		if err != nil {
			code, reason := inspectErrorCode(err)
			reject(code, reason)
			return
		}
		kind, payload = fileinspect.KindDrive, res
	default:
		reject(proto.CodeProtoMismatch, "unknown inspection mode "+o.Mode)
		return
	}

	if err := ctl.Send(proto.TSessionAccept, proto.SessionAccept{
		SessionID: o.SessionID, Kind: kind, Size: size}); err != nil {
		_ = stm.Close()
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		logx.Printf("file_inspect %s: marshal failed: %v", o.Path, err)
		_ = stm.Close()
		return
	}
	if len(data) > fileinspect.MaxResponseBytes {
		logx.Printf("file_inspect %s: result too large (%d bytes)", o.Path, len(data))
		_ = stm.Close()
		return
	}
	_, _ = stm.Write(data)
	_ = stm.Close()
}
