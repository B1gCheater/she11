package fileinspect

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTree(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("read %s = %q, %v; want %q", path, b, err, want)
	}
}

func TestMkdirRenameCopyMove(t *testing.T) {
	dir := t.TempDir()

	// mkdir is idempotent for directories, rejects files.
	made := filepath.Join(dir, "new", "deep")
	if res, err := Mkdir(made); err != nil || !res.OK || res.Kind != KindDir {
		t.Fatalf("mkdir: %+v %v", res, err)
	}
	if _, err := Mkdir(made); err != nil {
		t.Fatalf("mkdir again: %v", err)
	}
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Mkdir(file); err == nil {
		t.Fatal("mkdir over a file accepted")
	}

	// rename refuses to overwrite by default.
	src := filepath.Join(dir, "src.txt")
	dst := filepath.Join(dir, "dst.txt")
	assertFile(t, writeAndReturn(t, src, "one"), "one")
	assertFile(t, writeAndReturn(t, dst, "two"), "two")
	if _, err := Rename(src, dst, false); err == nil {
		t.Fatal("rename overwrote without --overwrite")
	}
	if res, err := Rename(src, dst, true); err != nil || !res.OK {
		t.Fatalf("rename overwrite: %+v %v", res, err)
	}
	assertFile(t, dst, "one")
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Fatal("rename source still exists")
	}

	// copy a tree (merge on overwrite), and reject self-copy.
	tree := filepath.Join(dir, "tree")
	writeTree(t, tree)
	copyTo := filepath.Join(dir, "copy")
	if res, err := Copy(tree, copyTo, false); err != nil || !res.OK || res.Kind != KindDir {
		t.Fatalf("copy tree: %+v %v", res, err)
	}
	assertFile(t, filepath.Join(copyTo, "a.txt"), "alpha")
	assertFile(t, filepath.Join(copyTo, "sub", "b.txt"), "beta")
	if err := os.WriteFile(filepath.Join(copyTo, "extra.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Copy(tree, copyTo, true); err != nil {
		t.Fatalf("copy merge: %v", err)
	}
	assertFile(t, filepath.Join(copyTo, "extra.txt"), "keep") // destination-only file survives
	if _, err := Copy(tree, filepath.Join(tree, "inner"), false); err == nil {
		t.Fatal("copy into itself accepted")
	}

	// copy of a single file to a sibling path is allowed.
	before := filepath.Join(dir, "sibling-a")
	after := filepath.Join(dir, "sibling-b")
	assertFile(t, writeAndReturn(t, before, "side"), "side")
	if _, err := Copy(before, after, false); err != nil {
		t.Fatalf("sibling copy: %v", err)
	}
	assertFile(t, after, "side")

	// move uses copy+delete fallback and removes the source.
	moveTo := filepath.Join(dir, "moved")
	if res, err := Move(tree, moveTo, false); err != nil || !res.OK {
		t.Fatalf("move: %+v %v", res, err)
	}
	assertFile(t, filepath.Join(moveTo, "sub", "b.txt"), "beta")
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatal("move source still exists")
	}
}

func writeAndReturn(t *testing.T, path, data string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
