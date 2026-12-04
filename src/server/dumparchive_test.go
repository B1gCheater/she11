package server

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[hdr.Name] = string(data)
	}
	return out
}

func TestArchiveOldDumps(t *testing.T) {
	folder := t.TempDir()
	logger := NewLogger(folder, "info", true)
	dumpDir := filepath.Join(folder, "shell_dump")
	if err := os.MkdirAll(dumpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	writeOld := func(name, content string) string {
		path := filepath.Join(dumpDir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a := writeOld("cmd_a.log", "alpha")
	writeOld("cmd_b.log", "beta")
	today := filepath.Join(dumpDir, "cmd_today.log")
	if err := os.WriteFile(today, []byte("today"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A dump that is still being written must never be archived, even when
	// its mtime is old enough to qualify.
	live, err := logger.SessionDump("cmd", "live0001")
	if err != nil {
		t.Fatal(err)
	}
	live.WriteLabeled("in", []byte("typed"))
	livePath := filepath.Join(dumpDir, "cmd_live0001.log")
	liveOld := os.Chtimes(livePath, old, old) == nil

	summaries, err := logger.ArchiveOldDumps(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 {
		t.Fatalf("summaries = %+v, want one day", summaries)
	}
	got := readArchive(t, summaries[0].Archive)
	if got["cmd_a.log"] != "alpha" || got["cmd_b.log"] != "beta" {
		t.Fatalf("archive content = %v", got)
	}
	if _, ok := got["cmd_today.log"]; ok {
		t.Fatal("today's dump was archived")
	}
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatal("archived source still exists")
	}
	if _, err := os.Stat(today); err != nil {
		t.Fatalf("today's dump disappeared: %v", err)
	}
	if liveOld {
		if _, ok := got["cmd_live0001.log"]; ok {
			t.Fatal("open dump was archived")
		}
	}

	live.Close()
	if liveOld {
		// The same day was already archived, so the second run must create a
		// suffixed archive rather than appending to a gzip file.
		second, err := logger.ArchiveOldDumps(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(second) != 1 || second[0].Archive == summaries[0].Archive {
			t.Fatalf("second run = %+v", second)
		}
		got = readArchive(t, second[0].Archive)
		if !strings.Contains(got["cmd_live0001.log"], "dHlwZWQ=") {
			t.Fatalf("live dump archive content = %q", got["cmd_live0001.log"])
		}
		if _, err := os.Stat(livePath); !os.IsNotExist(err) {
			t.Fatal("closed dump source still exists")
		}
	}

	// Idempotent: nothing left to archive.
	third, err := logger.ArchiveOldDumps(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 0 {
		t.Fatalf("third run archived %+v", third)
	}
}

func TestArchiveDisabled(t *testing.T) {
	folder := t.TempDir()
	logger := NewLogger(folder, "info", false)
	dumpDir := filepath.Join(folder, "shell_dump")
	if err := os.MkdirAll(dumpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dumpDir, "cmd_a.log")
	if err := os.WriteFile(path, []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	summaries, err := logger.ArchiveOldDumps(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 0 {
		t.Fatalf("disabled archiver produced %+v", summaries)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("disabled archiver touched the source: %v", err)
	}
}
