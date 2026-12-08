package filetransfer

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func writeTree(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "sub", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello a"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.bin"), bytes.Repeat([]byte{0, 1, 2, 255}, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "deep", "c.txt"), []byte("deep"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTripDirectory(t *testing.T) {
	for _, compress := range []string{"none", "gzip", "zstd"} {
		t.Run(compress, func(t *testing.T) {
			src := t.TempDir()
			writeTree(t, src)
			kind, total, files, err := Inspect(src)
			if err != nil || kind != "dir" || files != 3 || total == 0 {
				t.Fatalf("Inspect = %q %d %d %v", kind, total, files, err)
			}
			var buf bytes.Buffer
			sendStats, err := SendPath(&buf, src, Options{Compress: compress, Preserve: true}, total, files, nil)
			if err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "out")
			recvStats, err := ReceivePath(&buf, dst, kind, Options{Compress: compress, Preserve: true}, total, nil)
			if err != nil {
				t.Fatal(err)
			}
			if recvStats.Files != 3 || recvStats.Bytes != total {
				t.Fatalf("received files=%d bytes=%d want %d/%d", recvStats.Files, recvStats.Bytes, 3, total)
			}
			if sendStats.SHA256 != recvStats.SHA256 {
				t.Fatalf("sha mismatch")
			}
			for _, rel := range []string{"a.txt", "sub/b.bin", "sub/deep/c.txt"} {
				want, err := os.ReadFile(filepath.Join(src, rel))
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(dst, rel))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(want, got) {
					t.Fatalf("%s content mismatch", rel)
				}
			}
		})
	}
}

func TestRawDirectoryArchive(t *testing.T) {
	for _, compress := range []string{"none", "zstd"} {
		t.Run(compress, func(t *testing.T) {
			src := t.TempDir()
			writeTree(t, src)
			kind, total, files, err := Inspect(src)
			if err != nil || kind != "dir" {
				t.Fatalf("Inspect = %q %v", kind, err)
			}
			var wire bytes.Buffer
			if _, err := SendPath(&wire, src, Options{Compress: compress}, total, files, nil); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "out.tar.zstd")
			stats, err := ReceivePath(&wire, dst, kind, Options{Compress: compress, Raw: true}, total, nil)
			if err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(dst)
			if err != nil || fi.IsDir() {
				t.Fatalf("archive is not a file: %v", err)
			}
			data, err := os.ReadFile(dst)
			if err != nil || int64(len(data)) != stats.WireBytes {
				t.Fatalf("archive size %d != wire %d (%v)", len(data), stats.WireBytes, err)
			}
			var tarData []byte
			if compress == "none" {
				tarData = data
			} else {
				if len(data) < 4 || data[0] != 0x28 || data[1] != 0xb5 || data[2] != 0x2f || data[3] != 0xfd {
					t.Fatalf("missing zstd magic: % x", data[:4])
				}
				dec, err := zstd.NewReader(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				tarData, err = io.ReadAll(dec)
				dec.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			tr := tar.NewReader(bytes.NewReader(tarData))
			n := 0
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if hdr.Typeflag == tar.TypeReg {
					n++
				}
			}
			if n != 3 {
				t.Fatalf("archive entries = %d, want 3", n)
			}
		})
	}
}

func TestRoundTripSingleFile(t *testing.T) {
	for _, compress := range []string{"none", "gzip", "zstd"} {
		t.Run(compress, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "input.dat")
			payload := bytes.Repeat([]byte("abcdef"), 100000)
			if err := os.WriteFile(src, payload, 0o644); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			stats, err := SendPath(&buf, src, Options{Compress: compress}, int64(len(payload)), 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "out.dat")
			rs, err := ReceivePath(&buf, dst, "file", Options{Compress: compress}, stats.Bytes, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("content mismatch")
			}
			if rs.SHA256 != stats.SHA256 {
				t.Fatalf("sha mismatch")
			}
		})
	}
}

func TestCorruptedPayloadRejected(t *testing.T) {
	src := filepath.Join(t.TempDir(), "input.dat")
	if err := os.WriteFile(src, []byte("important data"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := SendPath(&buf, src, Options{}, 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	b[len(b)/2] ^= 0xff // flip a payload byte
	dst := filepath.Join(t.TempDir(), "out.dat")
	_, err := ReceivePath(bytes.NewReader(b), dst, "file", Options{}, 0, nil)
	if err == nil {
		t.Fatalf("corrupted payload was accepted")
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Fatalf("corrupted file was committed to disk")
	}
}

func TestOverwritePolicy(t *testing.T) {
	src := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := SendPath(&buf, src, Options{}, 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReceivePath(bytes.NewReader(buf.Bytes()), dst, "file", Options{}, 0, nil); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists, got %v", err)
	}
	if _, err := ReceivePath(bytes.NewReader(buf.Bytes()), dst, "file", Options{Overwrite: true}, 0, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "new" {
		t.Fatalf("overwrite produced %q", got)
	}
}

func TestMaxSizeRejected(t *testing.T) {
	src := filepath.Join(t.TempDir(), "in.bin")
	if err := os.WriteFile(src, bytes.Repeat([]byte("x"), 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := SendPath(&buf, src, Options{}, 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out.bin")
	if _, err := ReceivePath(bytes.NewReader(buf.Bytes()), dst, "file", Options{MaxSize: 100}, 0, nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}

func TestTraversalRejected(t *testing.T) {
	var buf bytes.Buffer
	tw := NewTrailerWriter(&buf)
	tarw := tar.NewWriter(tw)
	body := []byte("pwned")
	if err := tarw.WriteHeader(&tar.Header{Name: "../evil.txt", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tarw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dst := filepath.Join(root, "dest")
	if _, err := ReceivePath(bytes.NewReader(buf.Bytes()), dst, "dir", Options{}, 0, nil); err == nil {
		t.Fatalf("traversal entry accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("traversal wrote outside destination")
	}
}

func TestProgressMonotonic(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src)
	_, total, files, _ := Inspect(src)
	var last int64
	calls := 0
	progress := func(done, want int64) {
		if want != total {
			t.Fatalf("progress total = %d want %d", want, total)
		}
		if done < last {
			t.Fatalf("progress went backwards: %d -> %d", last, done)
		}
		last = done
		calls++
	}
	var buf bytes.Buffer
	if _, err := SendPath(&buf, src, Options{}, total, files, progress); err != nil {
		t.Fatal(err)
	}
	if calls == 0 || last != total {
		t.Fatalf("progress calls=%d last=%d total=%d", calls, last, total)
	}
}

func TestHashMatchesWire(t *testing.T) {
	src := filepath.Join(t.TempDir(), "f")
	body := []byte("hash me")
	if err := os.WriteFile(src, body, 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	stats, err := SendPath(&buf, src, Options{}, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	payload := b[:len(b)-trailerSize]
	h := sha256.Sum256(payload)
	if stats.WireSHA256 != bytesToHex(h[:]) {
		t.Fatalf("wire hash mismatch")
	}
	content := sha256.Sum256(body)
	if stats.SHA256 != bytesToHex(content[:]) {
		t.Fatalf("content hash mismatch")
	}
}

func bytesToHex(b []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, c := range b {
		out[i*2] = hexdigits[c>>4]
		out[i*2+1] = hexdigits[c&0xf]
	}
	return string(out)
}
