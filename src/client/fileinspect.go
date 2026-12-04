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
	return mode == proto.ModeFileStat || mode == proto.ModeFileList || mode == proto.ModeFileRead
}

func inspectErrorCode(err error) (int, string) {
	switch {
	case errors.Is(err, fileinspect.ErrIsDir):
		return proto.CodeFileIsDir, err.Error()
	case errors.Is(err, fileinspect.ErrIsLink):
		return proto.CodeFileIsLink, err.Error()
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
	if o.Path == "" {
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
