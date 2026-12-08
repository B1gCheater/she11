package commander

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildEditorPagesCoversFileAndSplitsOnLines(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 400; i++ {
		b.WriteString(strings.Repeat("x", 58))
		b.WriteString("\n")
	}
	data := b.String()
	path := writeTemp(t, "lines.txt", data)

	pages, err := buildEditorPages(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) < 2 {
		t.Fatalf("expected multiple pages, got %d", len(pages))
	}
	if pages[0].Start != 0 || pages[len(pages)-1].End != int64(len(data)) {
		t.Fatalf("pages do not cover the file: %+v", pages)
	}
	for i, p := range pages {
		if p.End <= p.Start {
			t.Fatalf("page %d is empty: %+v", i, p)
		}
		if i > 0 && pages[i-1].End != p.Start {
			t.Fatalf("gap between page %d and %d", i-1, i)
		}
		if data[p.End-1] != '\n' && p.End != int64(len(data)) {
			t.Fatalf("page %d does not end on a line boundary: %+v", i, p)
		}
		if i > 0 && p.LineStart != pages[i-1].LineEnd+1 {
			t.Fatalf("line numbers not contiguous: %+v -> %+v", pages[i-1], p)
		}
	}
	if pages[len(pages)-1].LineEnd != 400 {
		t.Fatalf("last line = %d, want 400", pages[len(pages)-1].LineEnd)
	}
}

func TestBuildEditorPagesEmptyFile(t *testing.T) {
	path := writeTemp(t, "empty.txt", "")
	pages, err := buildEditorPages(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 || pages[0].Start != 0 || pages[0].End != 0 || pages[0].LineStart != 1 {
		t.Fatalf("unexpected empty-file pages: %+v", pages)
	}
}

func TestBuildEditorPagesLongLineIsBounded(t *testing.T) {
	// A pathological single line larger than the reader buffer must still be
	// split into bounded pages instead of buffering megabytes per request.
	data := strings.Repeat("a", 200000) + "\n"
	path := writeTemp(t, "long.txt", data)
	pages, err := buildEditorPages(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) < 2 {
		t.Fatalf("huge line should be split, got %d page(s)", len(pages))
	}
	for i, p := range pages {
		if p.End <= p.Start {
			t.Fatalf("page %d is empty: %+v", i, p)
		}
		if size := p.End - p.Start; size > 4096+64<<10 {
			t.Fatalf("page %d is too large: %d bytes", i, size)
		}
		if i > 0 && pages[i-1].End != p.Start {
			t.Fatalf("gap in hard split at page %d", i)
		}
	}
	if pages[len(pages)-1].End != int64(len(data)) {
		t.Fatalf("pages do not cover the file: %+v", pages)
	}
}

func TestRebuildFileReplacesOnlyRequestedRanges(t *testing.T) {
	src := writeTemp(t, "orig.txt", "aaa\nbbb\nccc\nddd\n")
	dst := filepath.Join(t.TempDir(), "new.txt")
	edits := []stageEdit{
		{Start: 4, End: 8, Text: "BBB\n"},
		{Start: 12, End: 16, Text: "DDD"}, // no trailing newline on purpose
	}
	if err := rebuildFile(src, dst, 16, edits); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), "aaa\nBBB\nccc\nDDD"; got != want {
		t.Fatalf("rebuild = %q, want %q", got, want)
	}
}

func TestRebuildFileInsertionShiftsContent(t *testing.T) {
	src := writeTemp(t, "orig.txt", "one\ntwo\n")
	dst := filepath.Join(t.TempDir(), "new.txt")
	edits := []stageEdit{{Start: 4, End: 8, Text: "two\nthree\n"}}
	if err := rebuildFile(src, dst, 8, edits); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(dst)
	if got, want := string(raw), "one\ntwo\nthree\n"; got != want {
		t.Fatalf("rebuild = %q, want %q", got, want)
	}
}

func TestValidateEditsAcceptsKnownPagesAndRejectsStale(t *testing.T) {
	st := &webUIStage{
		size:  20,
		pages: []editorPageBound{{Start: 0, End: 10}, {Start: 10, End: 20}},
	}
	if err := validateEdits(st, []stageEdit{{Start: 0, End: 10, Text: "x"}}); err != nil {
		t.Fatalf("known page rejected: %v", err)
	}
	if err := validateEdits(st, []stageEdit{{Start: 0, End: 9, Text: "x"}}); err == nil {
		t.Fatal("stale range should be rejected")
	}
	if err := validateEdits(st, []stageEdit{
		{Start: 10, End: 20, Text: "a"},
		{Start: 0, End: 10, Text: "b"},
	}); err == nil {
		t.Fatal("unsorted ranges should be rejected")
	}
	if err := validateEdits(st, []stageEdit{{Start: 0, End: 25, Text: "x"}}); err == nil {
		t.Fatal("out-of-bounds range should be rejected")
	}
}

func TestLooksLikeBinaryFile(t *testing.T) {
	cases := []struct {
		name string
		data string
		want bool
	}{
		{"ascii", "hello\nworld\n", false},
		{"utf8", "你好 世界\n", false},
		{"nul", "abc\x00def", true},
		{"invalid-utf8", "abc\xff\xfe", true},
	}
	for _, tc := range cases {
		path := writeTemp(t, tc.name, tc.data)
		got, err := looksLikeBinaryFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("%s: binary=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDetectEOL(t *testing.T) {
	if got := detectEOL(writeTemp(t, "lf.txt", "a\nb\n")); got != "lf" {
		t.Fatalf("lf file detected as %q", got)
	}
	if got := detectEOL(writeTemp(t, "crlf.txt", "a\r\nb\r\n")); got != "crlf" {
		t.Fatalf("crlf file detected as %q", got)
	}
	if got := detectEOL(writeTemp(t, "none.txt", "single line")); got != "lf" {
		t.Fatalf("no-newline file detected as %q", got)
	}
}
