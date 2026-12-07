package filetransfer

import (
	"bytes"
	"io"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestParseZstdLevel(t *testing.T) {
	cases := map[string]zstd.EncoderLevel{
		"":        zstd.SpeedDefault,
		"default": zstd.SpeedDefault,
		"fastest": zstd.SpeedFastest,
		"better":  zstd.SpeedBetterCompression,
		"best":    zstd.SpeedBestCompression,
	}
	for name, want := range cases {
		got, err := ParseZstdLevel(name)
		if err != nil || got != want {
			t.Fatalf("ParseZstdLevel(%q) = (%v, %v), want %v", name, got, err, want)
		}
	}
	if _, err := ParseZstdLevel("ultra"); err == nil {
		t.Fatal("unknown zstd level accepted")
	}
}

func TestCompressorZstdLevelsRoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte("hello she11 zstd\n"), 1000)
	for _, level := range []string{"", "fastest", "default", "better", "best"} {
		var buf bytes.Buffer
		cw, err := compressor(&buf, "zstd", level)
		if err != nil {
			t.Fatalf("compressor(level=%q): %v", level, err)
		}
		if _, err := cw.Write(data); err != nil {
			t.Fatalf("write(level=%q): %v", level, err)
		}
		if err := cw.Close(); err != nil {
			t.Fatalf("close(level=%q): %v", level, err)
		}
		dr, err := decompressor(bytes.NewReader(buf.Bytes()), "zstd")
		if err != nil {
			t.Fatalf("decompressor(level=%q): %v", level, err)
		}
		got, err := io.ReadAll(dr)
		_ = dr.Close()
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("level=%q roundtrip: bytes=%d err=%v", level, len(got), err)
		}
	}
}
