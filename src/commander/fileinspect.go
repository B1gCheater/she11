package commander

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"she11/src/shared/fileinspect"
	"she11/src/shared/proto"
)

// InspectOptions controls one structured inspection request.
type InspectOptions struct {
	Offset    int
	Limit     int
	MaxBytes  int64
	ProtoKind string
	Context   context.Context
}

// inspectFile opens a read-only inspection session and returns the JSON result
// the client wrote on the data stream. The relay only copies bytes, so no new
// control message is involved.
func (c *Commander) inspectFile(servers []ServerConf, target, mode, path string, opts InspectOptions) (string, []byte, error) {
	if mode != proto.ModeFileRoots && strings.TrimSpace(path) == "" {
		return "", nil, codedErrorf(errCodeInvalidArgument, "path is required")
	}
	lc, id, caps, err := c.pickTargetInfo(servers, target, opts.ProtoKind)
	if err != nil {
		return "", nil, err
	}
	defer lc.conn.CloseWithError(0, "done")
	if mode == proto.ModeFileRoots {
		if !caps[proto.CapFileRoots] {
			return id, nil, codedErrorf(errCodeCapability,
				"client does not support drive/root listing (upgrade the client); nothing was submitted")
		}
	} else if !caps[proto.CapFileInspect] {
		return id, nil, codedErrorf(errCodeCapability,
			"client does not support structured file inspection (upgrade the client); nothing was submitted")
	}
	if !lc.hasFeature(proto.FeatureFile) {
		return id, nil, codedErrorf(errCodeCapability,
			"relay does not support file inspection (upgrade the relay); nothing was submitted")
	}

	o := proto.Open{
		ClientID: id, Mode: mode, Path: path,
		Offset: opts.Offset, Limit: opts.Limit, MaxBytes: opts.MaxBytes,
		Operator: "mcp",
	}
	stm, _, err := c.openSessionResult(lc, o)
	if err != nil {
		return id, nil, err
	}
	defer stm.Close()

	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	watchDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if d, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = d.SetReadDeadline(time.Now())
			}
			_ = lc.conn.CloseWithError(0, "cancelled")
		case <-watchDone:
		}
	}()
	defer close(watchDone)

	timeout := c.timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	data, err := io.ReadAll(io.LimitReader(idleStream{stm, timeout}, fileinspect.MaxResponseBytes+1))
	if ctx.Err() != nil {
		return id, nil, ErrCancelled
	}
	if err != nil {
		return id, nil, fmt.Errorf("read inspection result: %w", err)
	}
	if len(data) > fileinspect.MaxResponseBytes {
		return id, nil, fmt.Errorf("inspection result exceeds %d bytes", fileinspect.MaxResponseBytes)
	}
	return id, data, nil
}

// inspectToolResult keeps every schema-required field present on success and
// on failure so SDKs validating outputSchema never choke on a partial object.
func inspectToolResult(tool, clientID, path string, data []byte, err error) mcpToolResult {
	base := map[string]interface{}{
		"ok":        err == nil,
		"client_id": clientID,
		"path":      path,
	}
	switch tool {
	case "file_stat":
		base["kind"] = ""
		base["size"] = int64(0)
		base["mode"] = ""
		base["mtime"] = int64(0)
		var res fileinspect.StatResult
		if err == nil {
			err = json.Unmarshal(data, &res)
			base["kind"] = res.Entry.Kind
			base["size"] = res.Entry.Size
			base["mode"] = res.Entry.Mode
			base["mtime"] = res.Entry.MTime
			base["symlink_target"] = res.Entry.SymlinkTarget
		}
		if err != nil {
			return mcpEditErr(err, base)
		}
		return mcpToolResult{
			text:       fmt.Sprintf("%s: %s %d bytes", path, res.Entry.Kind, res.Entry.Size),
			structured: base,
		}
	case "file_list":
		base["entries"] = []fileinspect.Entry{}
		base["total"] = 0
		base["truncated"] = false
		var res fileinspect.ListResult
		if err == nil {
			err = json.Unmarshal(data, &res)
			base["entries"] = res.Entries
			base["total"] = res.Total
			base["truncated"] = res.Truncated
			base["next_offset"] = res.NextOffset
		}
		if err != nil {
			return mcpEditErr(err, base)
		}
		return mcpToolResult{
			text: fmt.Sprintf("%s: %d entries listed (total %d, truncated=%t)",
				path, len(res.Entries), res.Total, res.Truncated),
			structured: base,
		}
	case "file_read":
		base["kind"] = ""
		base["bytes"] = int64(0)
		base["encoding"] = "text"
		base["content"] = ""
		base["truncated"] = false
		var res fileinspect.ReadResult
		if err == nil {
			err = json.Unmarshal(data, &res)
			base["kind"] = res.Kind
			base["bytes"] = res.Bytes
			base["encoding"] = res.Encoding
			base["content"] = res.Content
			base["truncated"] = res.Truncated
		}
		if err != nil {
			return mcpEditErr(err, base)
		}
		return mcpToolResult{
			text:       fmt.Sprintf("%s: %d bytes %s (truncated=%t)", path, res.Bytes, res.Encoding, res.Truncated),
			structured: base,
		}
	}
	return mcpErr("unknown inspection tool: " + tool)
}
