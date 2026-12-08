// Package fileinspect implements read-only, structured filesystem inspection
// on a client. It backs the AI-facing file_stat/file_list/file_read tools:
// no shell is involved, so Windows and POSIX differences stay inside Go.
package fileinspect

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

const (
	KindFile    = "file"
	KindDir     = "dir"
	KindSymlink = "symlink"
	KindSpecial = "special"
	KindDrive   = "drive"
)

const (
	DefaultListLimit = 200
	MaxListLimit     = 1000
	DefaultReadBytes = 64 << 10
	MaxReadBytes     = 1 << 20
)

var (
	ErrIsDir  = errors.New("file_inspect: path is a directory")
	ErrIsLink = errors.New("file_inspect: path is a symlink")
	ErrExists = errors.New("file_inspect: destination already exists")
	ErrUnsafe = errors.New("file_inspect: unsafe path")
)

// Entry is one filesystem object. Paths are absolute-or-relative as seen on
// the client; symlinks are reported, never followed.
type Entry struct {
	Name          string `json:"name"`
	Path          string `json:"path,omitempty"`
	Kind          string `json:"kind"`
	Size          int64  `json:"size"`
	Mode          string `json:"mode,omitempty"`
	MTime         int64  `json:"mtime,omitempty"`
	SymlinkTarget string `json:"symlink_target,omitempty"`
}

// StatResult is the file_stat payload.
type StatResult struct {
	Path  string `json:"path"`
	Entry Entry  `json:"entry"`
}

// ListResult is one page of a directory listing. Entries are sorted by name;
// total counts all entries so an AI can page without guessing.
type ListResult struct {
	Path       string  `json:"path"`
	Entries    []Entry `json:"entries"`
	Total      int     `json:"total"`
	Truncated  bool    `json:"truncated"`
	NextOffset int     `json:"next_offset,omitempty"`
}

// OpResult is the payload of every client-local file operation. Kind reports
// the source kind (or the created kind for mkdir).
type OpResult struct {
	OK   bool   `json:"ok"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// DeleteResult is kept as an alias so existing callers keep compiling.
type DeleteResult = OpResult

// ReadResult is the file_read payload. Content is UTF-8 text when encoding is
// "text", otherwise standard base64 of the raw bytes.
type ReadResult struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Bytes     int64  `json:"bytes"`
	Encoding  string `json:"encoding"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated"`
}

func entryFrom(name, path string, info os.FileInfo) Entry {
	mode := info.Mode()
	kind := KindFile
	switch {
	case mode.IsDir():
		kind = KindDir
	case mode&os.ModeSymlink != 0:
		kind = KindSymlink
	case !mode.IsRegular():
		kind = KindSpecial
	}
	return Entry{
		Name:  name,
		Path:  path,
		Kind:  kind,
		Size:  info.Size(),
		Mode:  fmt.Sprintf("%04o", uint32(mode.Perm())),
		MTime: info.ModTime().Unix(),
	}
}

// Stat reports one path without following a final symlink.
func Stat(path string) (*StatResult, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	e := entryFrom(filepath.Base(filepath.Clean(path)), path, info)
	if e.Kind == KindSymlink {
		if target, err := os.Readlink(path); err == nil {
			e.SymlinkTarget = target
		}
	}
	return &StatResult{Path: path, Entry: e}, nil
}

// List returns one page of a directory. offset/limit are clamped to safe
// bounds; os.ReadDir is already sorted by filename, which keeps pages stable.
func List(path string, offset, limit int) (*ListResult, error) {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = DefaultListLimit
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	des, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	total := len(des)
	// An offset beyond the end is an empty page, not a negative slice capacity.
	// Callers relay this value straight from the network, so it must be clamped
	// here rather than trusted.
	if offset > total {
		offset = total
	}
	out := make([]Entry, 0, min(limit, total-offset))
	for i := offset; i < total && len(out) < limit; i++ {
		de := des[i]
		full := filepath.Join(path, de.Name())
		info, infoErr := de.Info()
		if infoErr != nil {
			continue // best effort: a racing deletion must not fail the page
		}
		e := entryFrom(de.Name(), full, info)
		if de.Type()&os.ModeSymlink != 0 {
			e.Kind = KindSymlink
			e.Size = 0
			if target, err := os.Readlink(full); err == nil {
				e.SymlinkTarget = target
			}
		}
		out = append(out, e)
	}
	res := &ListResult{Path: path, Entries: out, Total: total}
	if offset+len(out) < total {
		res.Truncated = true
		res.NextOffset = offset + len(out)
	}
	return res, nil
}

// Read returns the first maxBytes of a regular file. Binary content is
// base64-encoded so an AI never has to guess whether text is mangled.
func Read(path string, maxBytes int64) (*ReadResult, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultReadBytes
	}
	if maxBytes > MaxReadBytes {
		maxBytes = MaxReadBytes
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, ErrIsDir
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrIsLink
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	truncated := int64(len(buf)) > maxBytes
	if truncated {
		buf = buf[:maxBytes]
	}
	encoding, content := "text", string(buf)
	if looksBinary(buf) {
		encoding, content = "base64", base64.StdEncoding.EncodeToString(buf)
	}
	return &ReadResult{
		Path: path, Kind: KindFile, Bytes: int64(len(buf)),
		Encoding: encoding, Content: content, Truncated: truncated,
	}, nil
}

// Delete removes a file, symlink, or directory tree. os.RemoveAll is used for
// every kind: it removes a symlink itself without following it, and recurses
// into real directories. The guard rejects paths that could resolve to a
// filesystem root or the current directory, so a typo can never wipe a drive.
func Delete(path string) (*DeleteResult, error) {
	clean, err := safePath(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return nil, err
	}
	kind := kindOf(info)
	if err := os.RemoveAll(clean); err != nil {
		return nil, err
	}
	return &DeleteResult{OK: true, Path: clean, Kind: kind}, nil
}

// looksBinary catches bytes an AI should never receive as a raw text string:
// NUL, non-whitespace control characters, DEL, and invalid UTF-8. utf8.Valid
// alone is not enough - many binary headers are valid ASCII + NUL bytes.
func looksBinary(buf []byte) bool {
	for _, b := range buf {
		if b == 0 || b == 0x7f {
			return true
		}
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' && b != '\b' {
			return true
		}
	}
	return !utf8.Valid(buf)
}

// MaxResponseBytes bounds a single JSON result on the wire.
const MaxResponseBytes = 2 << 20
