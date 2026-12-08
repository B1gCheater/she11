package commander

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"she11/src/shared/filetransfer"
	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

// TransferOptions is one download/upload request. Zero values fall back to the
// [transfer] config section.
type TransferOptions struct {
	Compress    string
	ZstdLevel   string
	Overwrite   bool
	MaxSize     int64
	Rate        int64 // bytes per second, 0 = unlimited
	RateSet     bool
	Symlinks    string
	Preserve    bool
	IdleTimeout time.Duration
	JSON        bool
	Quiet       bool // MCP: no progress rendering
	Context     context.Context
	ProtoKind   string
	Raw         bool      // keep a downloaded directory as a tar archive file
	Writer      io.Writer // stream the payload here instead of writing a path
}

// ErrCancelled distinguishes a user/AI cancellation from a transport failure.
var ErrCancelled = errors.New("transfer cancelled")

// TransferResult is the machine-readable outcome.
type TransferResult struct {
	Direction   string `json:"direction"`
	ClientID    string `json:"client_id"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Kind        string `json:"kind"`
	Bytes       int64  `json:"bytes"`
	Files       int    `json:"files"`
	WireBytes   int64  `json:"wire_bytes"`
	SHA256      string `json:"sha256"`      // content hash (single file: sha256sum value)
	WireSHA256  string `json:"wire_sha256"` // hash of the compressed bytes on the wire
	DurationMs  int64  `json:"duration_ms"`
}

func (c *Commander) transferOptions(o TransferOptions) TransferOptions {
	if o.Compress == "" {
		o.Compress = c.cfg.Transfer.Compress
	}
	if o.ZstdLevel == "" {
		o.ZstdLevel = c.cfg.Transfer.ZstdLevel
	}
	if o.Symlinks == "" {
		o.Symlinks = c.cfg.Transfer.Symlinks
	}
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = time.Duration(c.cfg.Transfer.IdleTimeout) * time.Second
	}
	if o.MaxSize == 0 {
		o.MaxSize = c.cfg.Transfer.MaxSize
	}
	if !o.RateSet {
		o.Rate = c.cfg.Transfer.Rate
	}
	if !o.Preserve {
		o.Preserve = c.cfg.Transfer.Preserve
	}
	return o
}

func (c *Commander) checkFileCaps(lc *liveConn, caps map[string]bool, compress string) error {
	if !caps[proto.CapFile] {
		return codedErrorf(errCodeCapability,
			"client does not support file transfer (upgrade the client binary); nothing was submitted")
	}
	if !lc.hasFeature(proto.FeatureFile) {
		return codedErrorf(errCodeCapability,
			"relay does not support file transfer (upgrade the relay); nothing was submitted")
	}
	switch compress {
	case "", proto.CompressNone:
	case proto.CompressZstd:
		if !caps[proto.CapFileZstd] {
			return codedErrorf(errCodeCapability, "client does not support zstd compression")
		}
	case proto.CompressGzip:
		if !caps[proto.CapFileGzip] {
			return codedErrorf(errCodeCapability, "client does not support gzip compression")
		}
	default:
		return fmt.Errorf("unknown compression %q", compress)
	}
	return nil
}

// Download pulls a remote file or directory to the commander host.
func (c *Commander) Download(servers []ServerConf, target, remote, local string, opts TransferOptions) int {
	res, err := c.transferDownload(servers, target, remote, local, opts, nil)
	if err != nil {
		if errors.Is(err, ErrCancelled) || (opts.Context != nil && opts.Context.Err() != nil) {
			fmt.Fprintln(os.Stderr, "cancelled")
			return 130
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	printTransferResult(res, opts.JSON)
	return 0
}

// Upload pushes a local file or directory to the client.
func (c *Commander) Upload(servers []ServerConf, target, local, remote string, opts TransferOptions) int {
	res, err := c.transferUpload(servers, target, local, remote, opts, nil)
	if err != nil {
		if errors.Is(err, ErrCancelled) || (opts.Context != nil && opts.Context.Err() != nil) {
			fmt.Fprintln(os.Stderr, "cancelled")
			return 130
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	printTransferResult(res, opts.JSON)
	return 0
}

func (c *Commander) transferDownload(servers []ServerConf, target, remote, local string, opts TransferOptions, progressFn filetransfer.ProgressFunc) (*TransferResult, error) {
	start := time.Now()
	opts = c.transferOptions(opts)
	if strings.TrimSpace(remote) == "" {
		return nil, errors.New("remote path is required")
	}
	if local == "" {
		base := filepath.Base(strings.TrimRight(remote, "/\\"))
		if base == "" || base == "." || base == string(filepath.Separator) {
			base = "download"
		}
		local = base
	}
	lc, id, caps, err := c.pickTargetInfo(servers, target, opts.ProtoKind)
	if err != nil {
		return nil, err
	}
	defer lc.conn.CloseWithError(0, "done")
	if err := c.checkFileCaps(lc, caps, opts.Compress); err != nil {
		return nil, err
	}

	o := proto.Open{
		ClientID:  id,
		Mode:      proto.ModeFileGet,
		Path:      remote,
		Compress:  opts.Compress,
		Overwrite: opts.Overwrite,
		Preserve:  opts.Preserve,
		Symlinks:  opts.Symlinks,
		MaxSize:   opts.MaxSize,
		Operator:  "cli",
	}
	stm, res, err := c.openSessionResult(lc, o)
	if err != nil {
		return nil, err
	}
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	watchDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// Force a blocked Read/Write to return now, then close. Closing
			// alone is not always enough on a flow-controlled stream.
			if d, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = d.SetReadDeadline(time.Now())
			}
			if d, ok := stm.(interface{ SetWriteDeadline(time.Time) error }); ok {
				_ = d.SetWriteDeadline(time.Now())
			}
			_ = stm.Close()
			_ = lc.conn.CloseWithError(0, "cancelled")
		case <-watchDone:
		}
	}()
	defer close(watchDone)
	kind := res.Kind
	if kind == "" {
		kind = proto.KindFile
	}
	var p *progress
	var cb filetransfer.ProgressFunc
	if progressFn != nil {
		// Callers such as WebUI poll the transfer even in quiet mode.
		cb = progressFn
	} else if !opts.Quiet {
		p = newProgress("download", res.Size, opts.JSON)
		q := p
		cb = func(done, _ int64) { q.update(done) }
	}
	var src io.Reader = idleStream{stm, opts.IdleTimeout}
	if opts.Rate > 0 {
		src = newRateReader(src, opts.Rate, ctx)
	}
	fopts := filetransfer.Options{Compress: opts.Compress, ZstdLevel: opts.ZstdLevel, Overwrite: opts.Overwrite,
		Preserve: opts.Preserve, Symlinks: opts.Symlinks, MaxSize: opts.MaxSize, Raw: opts.Raw}
	var stats filetransfer.Stats
	if opts.Writer != nil {
		stats, err = filetransfer.ReceiveToWriter(src, kind, fopts, res.Size, cb, opts.Writer)
	} else {
		stats, err = filetransfer.ReceivePath(src, local, kind, fopts, res.Size, cb)
	}
	if ctx.Err() != nil {
		_ = stm.Close()
		if p != nil {
			p.finish("cancelled")
		}
		return nil, ErrCancelled
	}
	ack := proto.FileResult{SessionID: res.SessionID, OK: err == nil, Bytes: stats.Bytes,
		SHA256: stats.WireSHA256, ContentSHA256: stats.SHA256}
	if err != nil {
		ack.Reason = err.Error()
	}
	_ = lc.ctl.Send(proto.TFileResult, ack)
	_ = stm.Close()
	if err != nil {
		if p != nil {
			p.finish("failed")
		}
		return nil, err
	}
	if p != nil {
		p.finish("ok")
	}
	return &TransferResult{
		Direction: "download", ClientID: id, Source: remote, Destination: local,
		Kind: stats.Kind, Bytes: stats.Bytes, Files: stats.Files,
		WireBytes: stats.WireBytes, SHA256: stats.SHA256, WireSHA256: stats.WireSHA256,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func (c *Commander) transferUpload(servers []ServerConf, target, local, remote string, opts TransferOptions, progressFn filetransfer.ProgressFunc) (*TransferResult, error) {
	start := time.Now()
	opts = c.transferOptions(opts)
	if strings.TrimSpace(local) == "" {
		return nil, errors.New("local path is required")
	}
	if strings.TrimSpace(remote) == "" {
		return nil, errors.New("remote path is required")
	}
	kind, total, files, err := filetransfer.Inspect(local)
	if err != nil {
		return nil, err
	}
	if opts.MaxSize > 0 && total > opts.MaxSize {
		return nil, fmt.Errorf("%w: %d > %d", filetransfer.ErrTooLarge, total, opts.MaxSize)
	}
	lc, id, caps, err := c.pickTargetInfo(servers, target, opts.ProtoKind)
	if err != nil {
		return nil, err
	}
	defer lc.conn.CloseWithError(0, "done")
	if err := c.checkFileCaps(lc, caps, opts.Compress); err != nil {
		return nil, err
	}

	o := proto.Open{
		ClientID:  id,
		Mode:      proto.ModeFilePut,
		Path:      remote,
		Kind:      kind,
		Size:      total,
		Files:     files,
		Compress:  opts.Compress,
		Overwrite: opts.Overwrite,
		Preserve:  opts.Preserve,
		Symlinks:  opts.Symlinks,
		MaxSize:   opts.MaxSize,
		Operator:  "cli",
	}
	stm, _, err := c.openSessionResult(lc, o)
	if err != nil {
		return nil, err
	}
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	watchDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// Force a blocked Read/Write to return now, then close. Closing
			// alone is not always enough on a flow-controlled stream.
			if d, ok := stm.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = d.SetReadDeadline(time.Now())
			}
			if d, ok := stm.(interface{ SetWriteDeadline(time.Time) error }); ok {
				_ = d.SetWriteDeadline(time.Now())
			}
			_ = stm.Close()
			_ = lc.conn.CloseWithError(0, "cancelled")
		case <-watchDone:
		}
	}()
	defer close(watchDone)
	var p *progress
	var cb filetransfer.ProgressFunc
	if progressFn != nil {
		cb = progressFn
	} else if !opts.Quiet {
		p = newProgress("upload", total, opts.JSON)
		q := p
		cb = func(done, _ int64) { q.update(done) }
	}
	var dst io.Writer = idleStream{stm, opts.IdleTimeout}
	if opts.Rate > 0 {
		dst = newRateWriter(dst, opts.Rate, ctx)
	}
	stats, err := filetransfer.SendPath(dst, local,
		filetransfer.Options{Compress: opts.Compress, ZstdLevel: opts.ZstdLevel, Overwrite: opts.Overwrite,
			Preserve: opts.Preserve, Symlinks: opts.Symlinks, MaxSize: opts.MaxSize, Raw: opts.Raw},
		total, files, cb)
	_ = stm.Close()
	if err != nil {
		if p != nil {
			p.finish("failed")
		}
		return nil, err
	}
	stop := boundControl(lc, opts.IdleTimeout)
	env, waitErr := waitFor(lc.ctl, proto.TFileResult)
	stop()
	if waitErr != nil {
		if ctx.Err() != nil {
			if p != nil {
				p.finish("cancelled")
			}
			return nil, ErrCancelled
		}
		if p != nil {
			p.finish("failed")
		}
		return nil, fmt.Errorf("wait for receiver acknowledgement: %w", waitErr)
	}
	ack, decErr := proto.Decode[proto.FileResult](env)
	if decErr != nil {
		if p != nil {
			p.finish("failed")
		}
		return nil, fmt.Errorf("invalid receiver acknowledgement: %w", decErr)
	}
	if !ack.OK {
		if p != nil {
			p.finish("failed")
		}
		return nil, fmt.Errorf("receiver rejected transfer: %s", ack.Reason)
	}
	if !ackHashMatches(ack, stats) {
		if p != nil {
			p.finish("failed")
		}
		return nil, fmt.Errorf("receiver hash mismatch (content=%s wire=%s)", ack.ContentSHA256, ack.SHA256)
	}
	if ack.Bytes != 0 && ack.Bytes != stats.Bytes {
		if p != nil {
			p.finish("failed")
		}
		return nil, fmt.Errorf("receiver wrote %d bytes, sender read %d", ack.Bytes, stats.Bytes)
	}
	if p != nil {
		p.finish("ok")
	}
	return &TransferResult{
		Direction: "upload", ClientID: id, Source: local, Destination: remote,
		Kind: stats.Kind, Bytes: stats.Bytes, Files: stats.Files,
		WireBytes: stats.WireBytes, SHA256: stats.SHA256, WireSHA256: stats.WireSHA256,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func printTransferResult(res *TransferResult, jsonOut bool) {
	if jsonOut {
		b, _ := json.Marshal(res)
		fmt.Println(string(b))
		return
	}
	verb := "downloaded"
	if res.Direction == "upload" {
		verb = "uploaded"
	}
	fmt.Printf("%s %s -> %s: %s, %d file(s), %s, %dms\n",
		verb, res.Source, res.Destination, humanBytes(res.Bytes), res.Files,
		humanBytes(res.WireBytes), res.DurationMs)
}

// ackHashMatches accepts either the new content hash or the legacy wire hash.
func ackHashMatches(ack proto.FileResult, stats filetransfer.Stats) bool {
	if ack.ContentSHA256 != "" {
		return ack.ContentSHA256 == stats.SHA256
	}
	if ack.SHA256 != "" {
		return ack.SHA256 == stats.WireSHA256 || ack.SHA256 == stats.SHA256
	}
	return true
}

// idleStream bounds a transfer that stops making progress. Streams that do not
// expose deadlines (tests, pipes) pass through unchanged.
type idleStream struct {
	transport.Stream
	timeout time.Duration
}

func (s idleStream) Read(p []byte) (int, error) {
	if s.timeout > 0 {
		if d, ok := s.Stream.(interface{ SetReadDeadline(time.Time) error }); ok {
			_ = d.SetReadDeadline(time.Now().Add(s.timeout))
		}
	}
	return s.Stream.Read(p)
}

func (s idleStream) Write(p []byte) (int, error) {
	if s.timeout > 0 {
		if d, ok := s.Stream.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = d.SetWriteDeadline(time.Now().Add(s.timeout))
		}
	}
	return s.Stream.Write(p)
}
