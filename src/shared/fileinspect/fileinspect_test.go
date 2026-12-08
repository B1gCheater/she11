package fileinspect

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteFileDirAndSymlink(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "deep", "b.txt"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Delete(file)
	if err != nil || !res.OK || res.Kind != KindFile {
		t.Fatalf("delete file: res=%+v err=%v", res, err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}

	res, err = Delete(sub)
	if err != nil || !res.OK || res.Kind != KindDir {
		t.Fatalf("delete dir: res=%+v err=%v", res, err)
	}
	if _, err := os.Lstat(sub); !os.IsNotExist(err) {
		t.Fatalf("dir still exists: %v", err)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink("nowhere", link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	res, err = Delete(link)
	if err != nil || res.Kind != KindSymlink {
		t.Fatalf("delete symlink: res=%+v err=%v", res, err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("symlink still exists: %v", err)
	}

	for _, bad := range []string{"", ".", "..", "/"} {
		if _, err := Delete(bad); err == nil {
			t.Fatalf("unsafe path %q accepted", bad)
		}
	}
	if _, err := Delete(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing path err = %v, want IsNotExist", err)
	}
}

func TestListOffsetPastEndReturnsEmptyPage(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, offset := range []int{2, 3, 1_000_000} {
		page, err := List(dir, offset, 10)
		if err != nil {
			t.Fatalf("List(offset=%d): %v", offset, err)
		}
		if page.Total != 2 || len(page.Entries) != 0 || page.Truncated || page.NextOffset != 0 {
			t.Fatalf("offset=%d page = %+v", offset, page)
		}
	}
	empty := t.TempDir()
	page, err := List(empty, 1_000_000, 10)
	if err != nil || page.Total != 0 || len(page.Entries) != 0 {
		t.Fatalf("empty dir: page=%+v err=%v", page, err)
	}
}

func TestStatListRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	linkOK := os.Symlink("a.txt", link) == nil // Windows may refuse; the rest still applies

	st, err := Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if st.Entry.Kind != KindFile || st.Entry.Size != 6 {
		t.Fatalf("stat = %+v", st.Entry)
	}

	list, err := List(dir, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if list.Total < 2 || list.Truncated {
		t.Fatalf("list = %+v", list)
	}
	first := list.Entries[0].Name
	if first != "a.txt" && first != "link.txt" && first != "sub" {
		t.Fatalf("unexpected first entry %q", first)
	}

	page, err := List(dir, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !page.Truncated || page.NextOffset != 1 || len(page.Entries) != 1 {
		t.Fatalf("page1 = %+v", page)
	}
	page2, err := List(dir, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if page2.Entries[0].Name == page.Entries[0].Name {
		t.Fatal("paginated pages repeated an entry")
	}

	r, err := Read(file, 100)
	if err != nil {
		t.Fatal(err)
	}
	if r.Encoding != "text" || r.Content != "hello\n" || r.Truncated {
		t.Fatalf("read = %+v", r)
	}
	short, err := Read(file, 3)
	if err != nil {
		t.Fatal(err)
	}
	if short.Content != "hel" || !short.Truncated || short.Bytes != 3 {
		t.Fatalf("truncated read = %+v", short)
	}

	if _, err := Read(dir, 10); err != ErrIsDir {
		t.Fatalf("read dir err = %v, want ErrIsDir", err)
	}
	if linkOK {
		if _, err := Read(link, 10); err != ErrIsLink {
			t.Fatalf("read symlink err = %v, want ErrIsLink", err)
		}
		ls, err := Stat(link)
		if err != nil || ls.Entry.Kind != KindSymlink || ls.Entry.SymlinkTarget != "a.txt" {
			t.Fatalf("stat symlink = %+v, err = %v", ls, err)
		}
	}

	bin := filepath.Join(dir, "bin.dat")
	if err := os.WriteFile(bin, []byte{0xff, 0x00, 0xfe}, 0o644); err != nil {
		t.Fatal(err)
	}
	br, err := Read(bin, 100)
	if err != nil {
		t.Fatal(err)
	}
	if br.Encoding != "base64" {
		t.Fatalf("binary encoding = %q", br.Encoding)
	}
	raw, err := base64.StdEncoding.DecodeString(br.Content)
	if err != nil || !bytes.Equal(raw, []byte{0xff, 0x00, 0xfe}) {
		t.Fatalf("binary content = %v, err = %v", raw, err)
	}

	// An ELF-style header is valid UTF-8 but contains NUL: still binary.
	hdr := filepath.Join(dir, "hdr.bin")
	if err := os.WriteFile(hdr, []byte{0x7f, 'E', 'L', 'F', 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	hr, err := Read(hdr, 100)
	if err != nil || hr.Encoding != "base64" {
		t.Fatalf("ELF header encoding = %q, err = %v", hr.Encoding, err)
	}
}
