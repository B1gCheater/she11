package filetransfer

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"she11/src/shared/proto"
)

// Options controls one transfer. The zero value is safe: no compression, no
// overwrite, symlinks skipped, no receiver-side size limit.
type Options struct {
	Compress  string // none | zstd | gzip
	ZstdLevel string // fastest | default | better | best (only when Compress=zstd)
	Overwrite bool
	Preserve  bool
	Symlinks  string // skip | keep
	MaxSize   int64  // receiver cap in bytes, 0 = unlimited
	Raw       bool   // for directories: keep the wire stream as an archive file
}

// Stats describes a completed transfer.
type Stats struct {
	Kind       string
	Bytes      int64 // source bytes (uncompressed)
	Files      int
	WireBytes  int64  // bytes on the wire, trailer included
	SHA256     string // content hash (single file: the file's SHA-256)
	WireSHA256 string // hash of the bytes on the wire (after compression)
}

// ProgressFunc receives uncompressed progress. total is 0 when the sender
// could not report a size without an extra walk (a remote directory).
type ProgressFunc func(done, total int64)

var (
	// ErrExists means the destination already exists and overwrite is off.
	ErrExists = errors.New("file transfer: destination exists")
	// ErrTooLarge means the receiver-side size cap was exceeded.
	ErrTooLarge = errors.New("file transfer: size limit exceeded")
)

// InspectShallow reports kind and size without walking a directory. Directory
// downloads use it so a huge tree cannot exceed the relay's accept timeout just
// to compute a progress total; their progress is then intentionally
// indeterminate.
func InspectShallow(p string) (kind string, bytes int64, files int, err error) {
	st, err := os.Stat(p)
	if err != nil {
		return "", 0, 0, err
	}
	if st.IsDir() {
		return proto.KindDir, 0, 0, nil
	}
	return proto.KindFile, st.Size(), 1, nil
}

// Inspect reports the kind and (uncompressed) size of a local path.
func Inspect(p string) (kind string, bytes int64, files int, err error) {
	st, err := os.Stat(p)
	if err != nil {
		return "", 0, 0, err
	}
	if !st.IsDir() {
		return proto.KindFile, st.Size(), 1, nil
	}
	err = filepath.WalkDir(p, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if info.Mode().IsRegular() {
			bytes += info.Size()
			files++
		}
		return nil
	})
	return proto.KindDir, bytes, files, err
}

// SendPath streams src (file or directory) to w and appends the integrity
// trailer. total/files come from Inspect and only drive progress; passing
// zeros is valid and simply makes progress indeterminate.
func SendPath(w io.Writer, src string, opts Options, total int64, files int, progress ProgressFunc) (Stats, error) {
	st, err := os.Stat(src)
	if err != nil {
		return Stats{}, err
	}
	if opts.MaxSize > 0 && total > opts.MaxSize {
		return Stats{}, fmt.Errorf("%w: %d > %d", ErrTooLarge, total, opts.MaxSize)
	}
	tw := NewTrailerWriter(w)
	cw, err := compressor(tw, opts.Compress, opts.ZstdLevel)
	if err != nil {
		return Stats{}, err
	}
	content := sha256.New()
	sink := io.MultiWriter(cw, content)
	stats := Stats{}
	var done int64
	if !st.IsDir() {
		stats.Kind = proto.KindFile
		if err := sendFile(sink, src, &done, total, progress); err != nil {
			return Stats{}, err
		}
		stats.Files = 1
		stats.Bytes = done
	} else {
		stats.Kind = proto.KindDir
		n, err := sendTar(sink, src, opts, &done, total, progress)
		if err != nil {
			return Stats{}, err
		}
		stats.Files = n
		stats.Bytes = done
	}
	if err := cw.Close(); err != nil {
		return Stats{}, err
	}
	if err := tw.Close(); err != nil {
		return Stats{}, err
	}
	stats.WireBytes = tw.PayloadBytes()
	stats.SHA256 = hex.EncodeToString(content.Sum(nil))
	stats.WireSHA256 = hex.EncodeToString(tw.Sum())
	return stats, nil
}

func sendFile(w io.Writer, src string, done *int64, total int64, progress ProgressFunc) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = copyProgress(w, f, done, total, progress)
	return err
}

func sendTar(w io.Writer, src string, opts Options, done *int64, total int64, progress ProgressFunc) (int, error) {
	tw := tar.NewWriter(w)
	files := 0
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == src {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)

		switch {
		case d.IsDir():
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = name + "/"
			return tw.WriteHeader(hdr)
		case info.Mode()&os.ModeSymlink != 0:
			if opts.Symlinks != "keep" {
				return nil
			}
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			hdr, err := tar.FileInfoHeader(info, target)
			if err != nil {
				return err
			}
			hdr.Name = name
			return tw.WriteHeader(hdr)
		case info.Mode().IsRegular():
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = name
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := copyProgress(tw, f, done, total, progress)
			_ = f.Close()
			if copyErr != nil {
				return copyErr
			}
			files++
			return nil
		default:
			// Devices, sockets, FIFOs: not representable in a portable
			// archive; skip rather than fail the whole transfer.
			return nil
		}
	})
	if err != nil {
		return files, err
	}
	return files, tw.Close()
}

func copyProgress(dst io.Writer, src io.Reader, done *int64, total int64, progress ProgressFunc) (int64, error) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return *done, werr
			}
			*done += int64(n)
			if progress != nil {
				progress(*done, total)
			}
		}
		if errors.Is(err, io.EOF) {
			return *done, nil
		}
		if err != nil {
			return *done, err
		}
	}
}

// ReceiveToWriter streams one received payload to w instead of a filesystem
// path. WebUI downloads use this so the browser gets bytes immediately: a raw
// directory writes the compressed tar exactly as it arrives, a single file is
// decompressed first. The trailer is validated after the copy.
func ReceiveToWriter(r io.Reader, kind string, opts Options, total int64, progress ProgressFunc, w io.Writer) (Stats, error) {
	tr := NewTrailerReader(r)
	h := sha256.New()
	var src io.Reader
	if kind == proto.KindDir && opts.Raw {
		src = io.TeeReader(tr, h)
	} else {
		dr, err := decompressor(tr, opts.Compress)
		if err != nil {
			return Stats{}, err
		}
		defer dr.Close()
		src = io.TeeReader(dr, h)
	}
	pr := &progressReader{r: src, total: total, cb: progress}
	n, err := io.Copy(w, pr)
	if err != nil {
		return Stats{}, err
	}
	if err := tr.Finish(); err != nil {
		return Stats{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	files := 1
	if kind == proto.KindDir {
		files = 0 // unknown for a raw archive
	}
	return Stats{Kind: kind, Bytes: n, Files: files, WireBytes: n, SHA256: sum, WireSHA256: sum}, nil
}

// ReceivePath reads a payload from r and writes it to dst. kind selects raw
// file vs tar extraction; total is the expected uncompressed size for
// progress, or 0 when unknown.
func ReceivePath(r io.Reader, dst, kind string, opts Options, total int64, progress ProgressFunc) (Stats, error) {
	tr := NewTrailerReader(r)
	dr, err := decompressor(tr, opts.Compress)
	if err != nil {
		return Stats{}, err
	}
	defer dr.Close()
	content := sha256.New()
	src := io.TeeReader(dr, content)
	stats := Stats{Kind: kind}

	if kind == proto.KindDir && opts.Raw {
		// Keep the compressed tar exactly as it arrived on the wire. This is
		// what lets a browser download a directory as one .tar[.zstd|.gz]
		// file without re-compressing it locally.
		content := sha256.New()
		n, err := writeAtomic(dst, io.TeeReader(tr, content), 0o644, time.Time{}, opts, opts.MaxSize)
		if err != nil {
			return Stats{}, err
		}
		if err := tr.Finish(); err != nil {
			return Stats{}, err
		}
		sum := hex.EncodeToString(content.Sum(nil))
		stats.Bytes, stats.WireBytes = n, n
		stats.SHA256, stats.WireSHA256 = sum, sum
		return stats, nil
	}
	if kind == proto.KindDir {
		files, bytes, err := extractTar(src, dst, opts, progress, total)
		if err != nil {
			return Stats{}, err
		}
		if err := tr.Finish(); err != nil {
			return Stats{}, err
		}
		stats.Files, stats.Bytes = files, bytes
	} else {
		pr := &progressReader{r: src, total: total, cb: progress}
		n, err := writeAtomic(dst, pr, 0o644, time.Time{}, opts, opts.MaxSize)
		if err != nil {
			return Stats{}, err
		}
		if err := tr.Finish(); err != nil {
			return Stats{}, err
		}
		stats.Files, stats.Bytes = 1, n
	}
	stats.WireBytes = tr.PayloadBytes()
	stats.SHA256 = hex.EncodeToString(content.Sum(nil))
	stats.WireSHA256 = hex.EncodeToString(tr.Sum())
	return stats, nil
}

type progressReader struct {
	r     io.Reader
	total int64
	done  int64
	cb    ProgressFunc
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += int64(n)
		if p.cb != nil {
			p.cb(p.done, p.total)
		}
	}
	return n, err
}

func extractTar(r io.Reader, dst string, opts Options, progress ProgressFunc, expected int64) (int, int64, error) {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return 0, 0, err
	}
	if info, err := os.Lstat(dst); err != nil {
		return 0, 0, err
	} else if !info.IsDir() {
		return 0, 0, fmt.Errorf("%w: %s is not a directory", ErrExists, dst)
	}

	var (
		files        int
		total        int64
		createdFiles []string
		createdDirs  []string
	)
	cleanup := func() {
		for _, f := range createdFiles {
			_ = os.Remove(f)
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = os.Remove(createdDirs[i])
		}
	}

	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cleanup()
			return 0, 0, err
		}
		if hdr.Name == "" {
			continue
		}
		rel, err := sanitizeArchiveName(hdr.Name)
		if err != nil {
			cleanup()
			return 0, 0, err
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(dst, rel)

		switch hdr.Typeflag {
		case tar.TypeDir:
			if _, statErr := os.Lstat(target); os.IsNotExist(statErr) {
				if err := os.MkdirAll(target, modeOf(hdr)); err != nil {
					cleanup()
					return 0, 0, err
				}
				createdDirs = append(createdDirs, target)
			} else if statErr != nil {
				cleanup()
				return 0, 0, statErr
			}
			if opts.Preserve {
				_ = os.Chtimes(target, hdr.ModTime, hdr.ModTime)
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 {
				cleanup()
				return 0, 0, fmt.Errorf("file transfer: negative size for %q", hdr.Name)
			}
			existed := false
			if info, statErr := os.Lstat(target); statErr == nil {
				existed = true
				if info.IsDir() {
					cleanup()
					return 0, 0, fmt.Errorf("%w: %s is a directory", ErrExists, target)
				}
				if !opts.Overwrite {
					cleanup()
					return 0, 0, fmt.Errorf("%w: %s", ErrExists, target)
				}
			} else if !os.IsNotExist(statErr) {
				cleanup()
				return 0, 0, statErr
			}
			max := int64(0)
			if opts.MaxSize > 0 {
				max = opts.MaxSize - total
				if max <= 0 {
					cleanup()
					return 0, 0, ErrTooLarge
				}
			}
			var entryReader io.Reader = tr
			if progress != nil {
				base := total
				entryReader = &progressReader{r: tr, cb: func(n, _ int64) { progress(base+n, expected) }}
			}
			n, err := writeAtomic(target, entryReader, modeOf(hdr), hdr.ModTime, opts, max)
			if err != nil {
				cleanup()
				return 0, 0, err
			}
			total += n
			files++
			if !existed {
				createdFiles = append(createdFiles, target)
			}
		case tar.TypeSymlink:
			if opts.Symlinks != "keep" {
				continue
			}
			if err := createSymlink(target, dst, hdr.Linkname); err != nil {
				cleanup()
				return 0, 0, err
			}
		default:
			// Hard links and special files are skipped: restoring them can
			// escape the destination and is not needed for the transfer use case.
			continue
		}
	}
	return files, total, nil
}

func modeOf(hdr *tar.Header) os.FileMode {
	m := os.FileMode(hdr.Mode) & os.ModePerm
	if m == 0 {
		m = 0o644
	}
	return m
}

func createSymlink(target, root, linkname string) error {
	link := filepath.FromSlash(strings.ReplaceAll(linkname, "\\", "/"))
	if filepath.IsAbs(link) {
		return fmt.Errorf("file transfer: absolute symlink target %q", linkname)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(target), link))
	rootClean := filepath.Clean(root)
	if resolved != rootClean && !strings.HasPrefix(resolved, rootClean+string(os.PathSeparator)) {
		return fmt.Errorf("file transfer: symlink escapes destination %q", linkname)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	_ = os.Remove(target)
	return os.Symlink(link, target)
}

// writeAtomic writes r to target through a temporary file in the same
// directory. Overwrite replaces the destination; otherwise an existing path is
// an error. max caps the bytes written (0 = unlimited).
func writeAtomic(target string, r io.Reader, mode os.FileMode, mod time.Time, opts Options, max int64) (int64, error) {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	if info, err := os.Lstat(target); err == nil {
		if info.IsDir() {
			return 0, fmt.Errorf("%w: %s is a directory", ErrExists, target)
		}
		if !opts.Overwrite {
			return 0, fmt.Errorf("%w: %s", ErrExists, target)
		}
	} else if !os.IsNotExist(err) {
		return 0, err
	}

	tmp, err := os.CreateTemp(dir, ".she11part-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	fail := func(err error) (int64, error) {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return 0, err
	}

	var n int64
	buf := make([]byte, 32<<10)
	for {
		k, rerr := r.Read(buf)
		if k > 0 {
			if max > 0 && n+int64(k) > max {
				return fail(ErrTooLarge)
			}
			if _, werr := tmp.Write(buf[:k]); werr != nil {
				return fail(werr)
			}
			n += int64(k)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return fail(rerr)
		}
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return 0, err
	}
	if opts.Preserve {
		_ = os.Chmod(tmpName, mode)
		if !mod.IsZero() {
			_ = os.Chtimes(tmpName, mod, mod)
		}
	}
	if opts.Overwrite {
		_ = os.Remove(target) // Windows rename cannot replace an existing file
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return 0, err
	}
	return n, nil
}
