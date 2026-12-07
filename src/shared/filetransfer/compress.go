package filetransfer

import (
	"compress/gzip"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

// nopWriteCloser adapts a writer without adding a Close side effect.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// zstdReadCloser adapts zstd.Decoder, whose Close has no error result.
type zstdReadCloser struct{ *zstd.Decoder }

func (z zstdReadCloser) Close() error {
	z.Decoder.Close()
	return nil
}

// Zstd level names accepted in [transfer] zstd_level. "default" preserves the
// historical SpeedDefault behavior (roughly native zstd level 3).
const (
	ZstdFastest = "fastest"
	ZstdDefault = "default"
	ZstdBetter  = "better"
	ZstdBest    = "best"
)

// ParseZstdLevel maps a human-friendly name to the encoder level used by
// klauspost/compress. An empty string means the historical default.
func ParseZstdLevel(name string) (zstd.EncoderLevel, error) {
	switch name {
	case "", ZstdDefault:
		return zstd.SpeedDefault, nil
	case ZstdFastest:
		return zstd.SpeedFastest, nil
	case ZstdBetter:
		return zstd.SpeedBetterCompression, nil
	case ZstdBest:
		return zstd.SpeedBestCompression, nil
	default:
		return 0, fmt.Errorf("file transfer: unknown zstd level %q (want fastest|default|better|best)", name)
	}
}

// compressor wraps w with the requested algorithm. "none" is a no-op: for
// directories the tar container still runs, because a raw stream has no file
// boundaries.
func compressor(w io.Writer, kind, zstdLevel string) (io.WriteCloser, error) {
	switch kind {
	case "", "none":
		return nopWriteCloser{w}, nil
	case "gzip":
		return gzip.NewWriterLevel(w, 6)
	case "zstd":
		level, err := ParseZstdLevel(zstdLevel)
		if err != nil {
			return nil, err
		}
		return zstd.NewWriter(w,
			zstd.WithEncoderLevel(level),
			zstd.WithEncoderConcurrency(1),
		)
	default:
		return nil, fmt.Errorf("file transfer: unknown compression %q", kind)
	}
}

// decompressor unwraps r. The returned ReadCloser may be the input itself.
func decompressor(r io.Reader, kind string) (io.ReadCloser, error) {
	switch kind {
	case "", "none":
		return io.NopCloser(r), nil
	case "gzip":
		return gzip.NewReader(r)
	case "zstd":
		d, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		return zstdReadCloser{d}, nil
	default:
		return nil, fmt.Errorf("file transfer: unknown compression %q", kind)
	}
}
