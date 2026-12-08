package commander

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"she11/src/shared/fileinspect"
	"she11/src/shared/proto"
)

// FileOpsOptions controls one client-local file operation.
type FileOpsOptions struct {
	ProtoKind string
	Context   context.Context
	Overwrite bool
}

// FileOp runs a client-local mkdir/rename/copy/move and returns its structured
// result. Dest is ignored for mkdir. The relay only copies the JSON result.
func (c *Commander) FileOp(servers []ServerConf, target, src, dest, mode string, opts FileOpsOptions) (*fileinspect.OpResult, error) {
	if strings.TrimSpace(src) == "" {
		return nil, codedErrorf(errCodeInvalidArgument, "path is required")
	}
	if mode != proto.ModeFileMkdir && strings.TrimSpace(dest) == "" {
		return nil, codedErrorf(errCodeInvalidArgument, "destination is required")
	}
	lc, id, caps, err := c.pickTargetInfo(servers, target, opts.ProtoKind)
	if err != nil {
		return nil, err
	}
	defer lc.conn.CloseWithError(0, "done")
	if !caps[proto.CapFileOps] {
		return nil, codedErrorf(errCodeCapability,
			"client does not support local file operations (upgrade the client); nothing was submitted")
	}
	if !lc.hasFeature(proto.FeatureFile) {
		return nil, codedErrorf(errCodeCapability,
			"relay does not support file operations (upgrade the relay); nothing was submitted")
	}

	o := proto.Open{
		ClientID: id, Mode: mode, Path: src, Dest: dest,
		Overwrite: opts.Overwrite, Operator: "mcp",
	}
	stm, _, err := c.openSessionResult(lc, o)
	if err != nil {
		return nil, err
	}
	defer stm.Close()

	if ds, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = ds.SetReadDeadline(time.Now().Add(c.timeout))
		defer func() { _ = ds.SetReadDeadline(time.Time{}) }()
	}
	data, err := io.ReadAll(io.LimitReader(stm, fileinspect.MaxResponseBytes+1))
	if err != nil {
		return nil, codedErrorf(errCodeLost, "file operation: %v", err)
	}
	if len(data) > fileinspect.MaxResponseBytes {
		return nil, codedErrorf(errCodeInternal, "file operation: result too large")
	}
	var res fileinspect.OpResult
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, codedErrorf(errCodeInternal, "file operation: invalid result: %v", err)
	}
	if !res.OK {
		return nil, codedErrorf(errCodeInternal, "file operation failed for %q", src)
	}
	return &res, nil
}
