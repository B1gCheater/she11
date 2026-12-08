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

// DeleteOptions controls one delete request. Zero values use the configured
// transport and background context.
type DeleteOptions struct {
	ProtoKind string
	Context   context.Context
}

// DeleteResult is the machine-readable outcome of file_delete.
type DeleteResult struct {
	OK   bool   `json:"ok"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// Delete removes a file, symlink, or directory tree on a client. There is no
// recursive flag and no confirmation at this layer: the caller already chose
// the exact path. The client handles files, symlinks and trees with os.RemoveAll.
func (c *Commander) Delete(servers []ServerConf, target, path string, opts DeleteOptions) (*DeleteResult, error) {
	if strings.TrimSpace(path) == "" {
		return nil, codedErrorf(errCodeInvalidArgument, "path is required")
	}
	lc, id, caps, err := c.pickTargetInfo(servers, target, opts.ProtoKind)
	if err != nil {
		return nil, err
	}
	defer lc.conn.CloseWithError(0, "done")
	if !caps[proto.CapFileDelete] {
		return nil, codedErrorf(errCodeCapability,
			"client does not support file_delete (upgrade the client); nothing was submitted")
	}
	if !lc.hasFeature(proto.FeatureFile) {
		return nil, codedErrorf(errCodeCapability,
			"relay does not support file operations (upgrade the relay); nothing was submitted")
	}

	o := proto.Open{
		ClientID: id, Mode: proto.ModeFileDelete, Path: path, Operator: "mcp",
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
		return nil, codedErrorf(errCodeLost, "file_delete: %v", err)
	}
	if len(data) > fileinspect.MaxResponseBytes {
		return nil, codedErrorf(errCodeInternal, "file_delete: result too large")
	}
	var res DeleteResult
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, codedErrorf(errCodeInternal, "file_delete: invalid result: %v", err)
	}
	if !res.OK {
		return nil, codedErrorf(errCodeInternal, "file_delete failed for %q", path)
	}
	return &res, nil
}
