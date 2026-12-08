package fileinspect

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// safePath rejects paths that could resolve to a filesystem root or a
// traversal escape. Both absolute and client-relative paths are accepted.
func safePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("%w: path is required", ErrUnsafe)
	}
	clean := filepath.Clean(p)
	sep := string(filepath.Separator)
	if clean == "." || clean == ".." || clean == sep ||
		strings.HasPrefix(clean, ".."+sep) || clean == filepath.VolumeName(clean)+sep {
		return "", fmt.Errorf("%w: %q", ErrUnsafe, p)
	}
	return clean, nil
}

func kindOf(info os.FileInfo) string {
	switch {
	case info.IsDir():
		return KindDir
	case info.Mode()&os.ModeSymlink != 0:
		return KindSymlink
	case info.Mode().IsRegular():
		return KindFile
	default:
		return KindSpecial
	}
}

// inside reports whether child is parent itself or lives beneath it. Used to
// stop copy/move from recursing into their own destination tree.
func inside(parent, child string) bool {
	pa, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	ca, err := filepath.Abs(child)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(pa, ca)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

func prepareDest(dst string, overwrite bool) error {
	_, err := os.Lstat(dst)
	if err == nil {
		if !overwrite {
			return fmt.Errorf("%w: %s", ErrExists, dst)
		}
		return os.RemoveAll(dst)
	}
	if !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Mkdir creates a directory tree. An existing directory is a no-op; an
// existing file at the same path is rejected.
func Mkdir(path string) (*OpResult, error) {
	clean, err := safePath(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(clean)
	if err == nil {
		if info.IsDir() {
			return &OpResult{OK: true, Path: clean, Kind: KindDir}, nil
		}
		return nil, fmt.Errorf("%w: %s", ErrExists, clean)
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(clean, 0o755); err != nil {
		return nil, err
	}
	return &OpResult{OK: true, Path: clean, Kind: KindDir}, nil
}

// Rename changes a name with os.Rename. It never falls back to copy+delete:
// use Move for that.
func Rename(src, dst string, overwrite bool) (*OpResult, error) {
	s, d, info, err := opPaths(src, dst)
	if err != nil {
		return nil, err
	}
	if s == d {
		return &OpResult{OK: true, Path: d, Kind: kindOf(info)}, nil
	}
	if info.IsDir() && inside(s, d) {
		return nil, fmt.Errorf("%w: destination inside source", ErrUnsafe)
	}
	if err := prepareDest(d, overwrite); err != nil {
		return nil, err
	}
	if err := os.Rename(s, d); err != nil {
		return nil, err
	}
	return &OpResult{OK: true, Path: d, Kind: kindOf(info)}, nil
}

// Copy duplicates a file, symlink, or directory tree on the client. For
// directories, overwrite=true merges: same-path entries are replaced but
// destination-only files are left untouched.
func Copy(src, dst string, overwrite bool) (*OpResult, error) {
	s, d, info, err := opPaths(src, dst)
	if err != nil {
		return nil, err
	}
	if info.IsDir() && inside(s, d) {
		return nil, fmt.Errorf("%w: destination inside source", ErrUnsafe)
	}
	if err := copySource(s, d, info, overwrite); err != nil {
		return nil, err
	}
	return &OpResult{OK: true, Path: d, Kind: kindOf(info)}, nil
}

// Move cuts a path locally. os.Rename is tried first; cross-device failures
// fall back to copy+delete. If the final delete fails both copies remain and
// the error is reported — nothing is silently discarded.
func Move(src, dst string, overwrite bool) (*OpResult, error) {
	s, d, info, err := opPaths(src, dst)
	if err != nil {
		return nil, err
	}
	if s == d {
		return &OpResult{OK: true, Path: d, Kind: kindOf(info)}, nil
	}
	if info.IsDir() && inside(s, d) {
		return nil, fmt.Errorf("%w: destination inside source", ErrUnsafe)
	}
	if err := prepareDest(d, overwrite); err != nil {
		return nil, err
	}
	if err := os.Rename(s, d); err == nil {
		return &OpResult{OK: true, Path: d, Kind: kindOf(info)}, nil
	}
	if err := copySource(s, d, info, true); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(s); err != nil {
		return nil, fmt.Errorf("move: copied to %s but failed to remove source %s: %w", d, s, err)
	}
	return &OpResult{OK: true, Path: d, Kind: kindOf(info)}, nil
}

func opPaths(src, dst string) (string, string, os.FileInfo, error) {
	s, err := safePath(src)
	if err != nil {
		return "", "", nil, err
	}
	d, err := safePath(dst)
	if err != nil {
		return "", "", nil, err
	}
	info, err := os.Lstat(s)
	if err != nil {
		return "", "", nil, err
	}
	return s, d, info, nil
}

func copySource(src, dst string, info os.FileInfo, overwrite bool) error {
	switch kindOf(info) {
	case KindDir:
		return copyDir(src, dst, info, overwrite)
	case KindSymlink, KindFile:
		return copyEntry(src, dst, info, overwrite)
	default:
		return fmt.Errorf("file_copy: unsupported source kind %q", kindOf(info))
	}
}

func ensureDir(dst string, info os.FileInfo, overwrite bool) error {
	fi, err := os.Lstat(dst)
	if err == nil {
		if fi.IsDir() {
			return nil
		}
		if !overwrite {
			return fmt.Errorf("%w: %s", ErrExists, dst)
		}
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.MkdirAll(dst, info.Mode().Perm())
}

func copyDir(src, dst string, info os.FileInfo, overwrite bool) error {
	if err := ensureDir(dst, info, overwrite); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		sp := filepath.Join(src, e.Name())
		dp := filepath.Join(dst, e.Name())
		si, err := os.Lstat(sp)
		if err != nil {
			return err
		}
		if si.IsDir() {
			if err := copyDir(sp, dp, si, overwrite); err != nil {
				return err
			}
			continue
		}
		if err := copyEntry(sp, dp, si, overwrite); err != nil {
			return err
		}
	}
	return nil
}

func copyEntry(src, dst string, info os.FileInfo, overwrite bool) error {
	if err := prepareDest(dst, overwrite); err != nil {
		return err
	}
	switch kindOf(info) {
	case KindSymlink:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case KindFile:
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		_ = os.Chmod(dst, info.Mode().Perm())
		_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
		return nil
	default:
		return fmt.Errorf("file_copy: unsupported entry kind %q", kindOf(info))
	}
}
