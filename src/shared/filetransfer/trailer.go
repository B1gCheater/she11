// Package filetransfer implements the streaming data plane for file transfer.
//
// The relay is a dumb byte copier: everything the receiver needs to validate
// the transfer travels in-band. The wire payload is followed by a fixed
// 40-byte trailer: SHA-256 of the payload, then the payload length. Hashing the
// bytes the receiver actually read (after any compression) means a corrupted
// file is never committed to disk, no matter which hop failed.
package filetransfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
)

const (
	trailerSize = 40 // 32-byte SHA-256 + 8-byte big-endian length
	readChunk   = 32 << 10
)

// ErrBadTrailer means the stream ended without a complete trailer.
var ErrBadTrailer = errors.New("file transfer: missing or truncated trailer")

// ErrChecksum means the payload did not match the trailer's SHA-256/length.
var ErrChecksum = errors.New("file transfer: checksum mismatch")

// TrailerWriter hashes everything written through it and appends the trailer
// on Close. It must be the last wrapper in the write chain, closest to the
// stream, so the hash covers exactly the bytes that leave this process.
type TrailerWriter struct {
	w io.Writer
	h hash.Hash
	n int64
}

// NewTrailerWriter wraps w.
func NewTrailerWriter(w io.Writer) *TrailerWriter {
	return &TrailerWriter{w: w, h: sha256.New()}
}

func (t *TrailerWriter) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if n > 0 {
		_, _ = t.h.Write(p[:n])
		t.n += int64(n)
	}
	return n, err
}

// Close writes the trailer. It does not close the underlying writer; the
// caller owns the stream.
func (t *TrailerWriter) Close() error {
	var trailer [trailerSize]byte
	copy(trailer[:32], t.h.Sum(nil))
	binary.BigEndian.PutUint64(trailer[32:], uint64(t.n))
	_, err := t.w.Write(trailer[:])
	return err
}

// PayloadBytes is the number of payload bytes written so far.
func (t *TrailerWriter) PayloadBytes() int64 { return t.n }

// Sum is the payload SHA-256.
func (t *TrailerWriter) Sum() []byte { return t.h.Sum(nil) }

// TrailerReader returns payload bytes and withholds the final 40 bytes until
// the underlying reader reaches EOF, then validates the trailer. Read returns
// ErrBadTrailer/ErrChecksum instead of io.EOF when validation fails.
type TrailerReader struct {
	r       io.Reader
	pending []byte
	tmp     []byte
	h       hash.Hash
	n       int64
	done    bool
	err     error
}

// NewTrailerReader wraps r.
func NewTrailerReader(r io.Reader) *TrailerReader {
	return &TrailerReader{r: r, tmp: make([]byte, readChunk), h: sha256.New()}
}

func (t *TrailerReader) Read(p []byte) (int, error) {
	if t.done {
		return 0, t.err
	}
	for {
		// Emit everything except the last trailerSize bytes.
		if len(t.pending) > trailerSize {
			k := copy(p, t.pending[:len(t.pending)-trailerSize])
			_, _ = t.h.Write(p[:k])
			t.n += int64(k)
			t.pending = t.pending[k:]
			return k, nil
		}
		if len(p) == 0 {
			return 0, nil
		}
		n, err := t.r.Read(t.tmp)
		if n > 0 {
			t.pending = append(t.pending, t.tmp[:n]...)
			continue
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			return t.finish()
		}
		t.err = err
		t.done = true
		return 0, err
	}
}

func (t *TrailerReader) finish() (int, error) {
	t.done = true
	if len(t.pending) != trailerSize {
		t.err = ErrBadTrailer
		return 0, t.err
	}
	wantHash := t.pending[:32]
	wantLen := binary.BigEndian.Uint64(t.pending[32:])
	if wantLen != uint64(t.n) || !bytes.Equal(wantHash, t.h.Sum(nil)) {
		t.err = ErrChecksum
		return 0, t.err
	}
	t.err = io.EOF
	return 0, io.EOF
}

// Finish drains any bytes the caller did not consume (a tar reader stops at
// the archive end marker before the trailer) and returns the validation error.
// It returns io.EOF after a valid trailer.
func (t *TrailerReader) Finish() error {
	if t.done {
		if errors.Is(t.err, io.EOF) {
			return nil
		}
		return t.err
	}
	buf := make([]byte, readChunk)
	for {
		n, err := t.Read(buf)
		if n > 0 {
			// Payload after the consumer stopped means the stream and the
			// archive disagree about where the payload ends.
			t.err = ErrUnexpectedData
			t.done = true
			return t.err
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// ErrUnexpectedData means the consumer stopped before the end of the payload.
var ErrUnexpectedData = errors.New("file transfer: trailing payload after archive end")

// PayloadBytes is the number of payload bytes consumed so far.
func (t *TrailerReader) PayloadBytes() int64 { return t.n }

// Sum is the payload SHA-256 computed so far.
func (t *TrailerReader) Sum() []byte { return t.h.Sum(nil) }
